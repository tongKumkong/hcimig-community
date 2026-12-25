#!/bin/sh
# Test the agent-cleanup part of bootimg/rootfs/usr/lib/hcimig/finalize.sh in
# a container (the script needs bash 4+; macOS has 3.2):
#   scripts/test-finalize-agent-cleanup.sh
# The block between "# BEGIN agent-cleanup" and "# END agent-cleanup" is run
# against directory trees made inside the container's own /tmp, standing in
# for a mounted Linux root and a mounted Windows volume. Nothing outside the
# container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-agent-cleanup.sh --inside
fi

# The Windows startup task is removed from the offline registry with the
# hivex tools the boot image carries (the same as the VirtIO work).
need="hivexget hivexsh hivexregedit python3"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u   # as finalize.sh runs: no -e
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
bash -n "$FIN" && echo "ok   bash -n finalize.sh"
T=$(mktemp -d /tmp/agent-cleanup-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
OUT=$T/out.txt
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }

# Stand-ins for the helpers finalize.sh defines before the block.
WARNINGS=0; CUR=detect
log()  { echo "[finalize] $*"; }
warn() { echo "[finalize] WARN: $*"; WARNINGS=$((WARNINGS+1)); echo "##hcimig step=$CUR status=warn msg=$*"; }
mark() { local s=$1 st=$2; shift 2; [ "$st" = start ] && CUR=$s; echo "##hcimig step=$s status=$st msg=$*"; }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*"; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
eval "$(sed -n '/^ci() {/,/^}/p' "$FIN")"
# What writes a registry file (hcimig hive) has its own test: test-finalize-winwrite.sh.
HCIMIG_BIN=$T/hcimig; printf '#!/bin/sh\ncase "$2" in settle) cp "$3" "$4"; echo clean ;; put) cat "$3" > "$4" ;; esac\n' > "$HCIMIG_BIN"; chmod +x "$HCIMIG_BIN"
eval "$(sed -n '/^# BEGIN winwrite/,/^# END winwrite/p' "$FIN")"
eval "$(sed -n '/^# BEGIN agent-cleanup/,/^# END agent-cleanup/p' "$FIN")"
type agent_cleanup >/dev/null 2>&1 && ok "the agent-cleanup block loads on its own" || { fail "block not found"; exit 1; }

has()   { grep -qF -- "$1" "$OUT" || fail "output lacks: $1"; }
gone()  { [ ! -e "$1" ] && [ ! -L "$1" ] && ok "removed: ${1#$T}" || fail "still there: $1"; }
there() { { [ -e "$1" ] || [ -L "$1" ]; } && ok "kept: ${1#$T}" || fail "removed but must stay: $1"; }

# ---------------------------------------------------------------- Linux root
G=$T/guest; OUTSIDE=$T/outside
mkdir -p "$G/usr/local/bin" "$G/root/.cache/hcimig/log-spool-0123456789ab" "$G/root/.cache/hcimig/log-spool-ffffffffffff" \
  "$G/etc" "$G/opt" "$G/data/home/u" "$G/var" "$G/proc" "$OUTSIDE"
echo x > "$G/usr/local/bin/hcimig"; echo x > "$G/usr/local/bin/other-tool"
echo x > "$G/root/.cache/hcimig/log-spool-0123456789ab/events.jsonl"; echo x > "$G/root/.cache/hcimig/log-spool-0123456789ab/state.json"
echo x > "$G/root/.cache/hcimig/log-spool-ffffffffffff/events.jsonl"; echo x > "$G/root/.cache/unrelated"
echo root:x:0:0 > "$G/etc/passwd"
echo victim > "$OUTSIDE/hcimig-victim"; mkdir -p "$OUTSIDE/hcimig-dir"; echo victim > "$OUTSIDE/hcimig-dir/keep"
# links that point out of the guest, absolute and relative
ln -s "$OUTSIDE" "$G/opt/abs"
ln -s ../../../../../../../../.. "$G/opt/rel"
ln -s "$OUTSIDE/hcimig-victim" "$G/usr/local/bin/hcimig-link"
# a link inside the guest, followed as the guest would: /home -> /data/home
ln -s /data/home "$G/home"; echo x > "$G/data/home/u/hcimig"
mkdir -p "$G/var/log-spool-77"
echo x > "$G/proc/hcimig"
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf '%s\n' \
  "program	/usr/local/bin/hcimig" \
  "spool	/root/.cache/hcimig/log-spool-0123456789ab" \
  "dir	/root/.cache/hcimig" \
  "program	/etc/passwd" \
  "spool	/etc" \
  "program	/opt/abs/hcimig-victim" \
  "dir	/opt/rel${OUTSIDE}/hcimig-dir" \
  "program	/usr/local/bin/hcimig-link" \
  "program	/home/u/hcimig" \
  "program	/usr/bin/hcimig-not-there" \
  "spool	/var/log-spool-77" \
  "program	/proc/hcimig" \
  "program	relative/hcimig" \
  "dir	/")")
agent_cleanup "$G" linux > "$OUT" 2>&1
agent_cleanup "$G" linux >> "$OUT" 2>&1   # a second root: not run twice
[ "$(grep -c 'step=agent-cleanup status=start' "$OUT")" = 1 ] && ok "runs once" || fail "ran twice"
gone "$G/usr/local/bin/hcimig"
gone "$G/root/.cache/hcimig/log-spool-0123456789ab"
gone "$G/root/.cache/hcimig"
gone "$G/data/home/u/hcimig"
there "$G/usr/local/bin/other-tool"
there "$G/root/.cache/unrelated"
there "$G/etc/passwd"
there "$G/etc"
there "$OUTSIDE/hcimig-victim"
there "$OUTSIDE/hcimig-dir/keep"
there "$G/usr/local/bin/hcimig-link"
there "$G/var/log-spool-77"
there "$G/proc/hcimig"
there "$G/opt/abs"
has "agent cleanup: removed /usr/local/bin/hcimig"
has "agent cleanup: removed /root/.cache/hcimig/log-spool-0123456789ab"
has "agent cleanup: removed /root/.cache/hcimig"
has "agent cleanup: removed /home/u/hcimig"
has "WARN: agent cleanup: refused /etc/passwd: not named hcimig*"
has "WARN: agent cleanup: refused /etc: not named hcimig*"
has "agent cleanup: not found /opt/abs/hcimig-victim"
has "agent cleanup: not found /opt/rel${OUTSIDE}/hcimig-dir"
has "WARN: agent cleanup: refused /usr/local/bin/hcimig-link: it is a symbolic link"
has "agent cleanup: not found /usr/bin/hcimig-not-there"
has "WARN: agent cleanup: refused /var/log-spool-77: a log spool outside a folder named hcimig*"
has "WARN: agent cleanup: refused /proc/hcimig: /proc here belongs to the boot image, not to the guest"
has "WARN: agent cleanup: refused relative/hcimig: not an absolute path"
has "WARN: agent cleanup: refused /: it is the root of the guest"
has "[finalize] RESULT agent-cleanup removed=4 not-found=3 refused=7 skipped=0"
has "##hcimig step=agent-cleanup status=ok msg=copy of the hcimig agent: 4 removed, 3 not found, 7 refused, 0 skipped"
has "##hcimig step=agent-cleanup status=warn msg=agent cleanup: refused /etc/passwd"

# not asked, or another system: nothing happens
AGENT_CLEANUP_DONE=0; echo x > "$G/usr/local/bin/hcimig"
OPT[agent_cleanup]=0; agent_cleanup "$G" linux > "$OUT" 2>&1
[ ! -s "$OUT" ] && [ -e "$G/usr/local/bin/hcimig" ] && ok "agent_cleanup=0: nothing done" || fail "ran although not asked"
OPT[agent_cleanup]=1; OPT[agent_os]=windows; agent_cleanup "$G" linux > "$OUT" 2>&1
[ ! -s "$OUT" ] && [ -e "$G/usr/local/bin/hcimig" ] && ok "a Windows agent's paths are not looked for on Linux" || fail "ran on the wrong system"

# --------------------------------------- the service left by the install (G)
S=$T/svc
mkdir -p "$S/etc/systemd/system/multi-user.target.wants" "$S/usr/local/sbin" "$S/var/lib/hcimig" "$S/lib/systemd/system"
echo unit > "$S/etc/systemd/system/hcimig-agent.service"
ln -s /etc/systemd/system/hcimig-agent.service "$S/etc/systemd/system/multi-user.target.wants/hcimig-agent.service"
echo other > "$S/lib/systemd/system/sshd.service"; echo x > "$S/usr/local/sbin/hcimig"; echo y > "$S/usr/local/sbin/other"; echo '{}' > "$S/var/lib/hcimig/node.json"
printf '#!/bin/sh\necho mine\n(while :; do x; done) \& # hcimig-agent\nexit 0\n' > "$S/etc/rc.local"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf '%s\n' \
  "dir	/var/lib/hcimig" \
  "program	/usr/local/sbin/hcimig" \
  "unit	/etc/systemd/system/hcimig-agent.service" \
  "unit	/etc/systemd/system/multi-user.target.wants/hcimig-agent.service" \
  "unit	/lib/systemd/system/sshd.service" \
  "rcline	/etc/rc.local")")
agent_cleanup "$S" linux > "$OUT" 2>&1
gone "$S/var/lib/hcimig"
gone "$S/usr/local/sbin/hcimig"
there "$S/usr/local/sbin/other"
gone "$S/etc/systemd/system/hcimig-agent.service"
gone "$S/etc/systemd/system/multi-user.target.wants/hcimig-agent.service"
there "$S/lib/systemd/system/sshd.service"
grep -q 'hcimig-agent' "$S/etc/rc.local" && fail "the rc.local line stays" || ok "the rc.local line is gone"
grep -q 'echo mine' "$S/etc/rc.local" && ok "the rest of rc.local stays" || fail "rc.local lost other lines"
has "WARN: agent cleanup: refused /lib/systemd/system/sshd.service: not hcimig-agent.service"
has "[finalize] RESULT agent-cleanup removed=5 not-found=0 refused=1 skipped=0"

# SUSE 11: the line is in /etc/init.d/after.local; no other file of that
# name is touched.
U=$T/suse; mkdir -p "$U/etc/init.d" "$U/home/x"
for f in "$U/etc/init.d/after.local" "$U/home/x/after.local"; do printf '#!/bin/sh\necho mine\n/bin/sh -c x \& # hcimig-agent\n' > "$f"; done
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf 'rcline\t/etc/init.d/after.local\nrcline\t/home/x/after.local\n')")
agent_cleanup "$U" linux > "$OUT" 2>&1
grep -q hcimig-agent "$U/etc/init.d/after.local" && fail "SUSE: the after.local line stays" || ok "SUSE: the after.local line is gone"
grep -q 'echo mine' "$U/etc/init.d/after.local" && grep -q hcimig-agent "$U/home/x/after.local" && [ "$AC_REFUSED" = 1 ] && ok "SUSE: the rest of after.local stays, and a file of that name elsewhere is refused" || fail "SUSE: more was changed than the line"

# Red Hat / CentOS 5 and 6: /etc/rc.local is a link to rc.d/rc.local (seen
# on a real CentOS 6.6: the line stayed in the new VM). A link is followed
# one step, inside the guest only, to a file named rc.local.
E=$T/el6; mkdir -p "$E/etc/rc.d" "$T/outside"
printf '#!/bin/sh\ntouch /var/lock/subsys/local\n/bin/sh -c x \& # hcimig-agent\n' > "$E/etc/rc.d/rc.local"; ln -s rc.d/rc.local "$E/etc/rc.local"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf 'rcline\t/etc/rc.local\n')")
agent_cleanup "$E" linux > "$OUT" 2>&1
grep -q 'hcimig-agent' "$E/etc/rc.d/rc.local" && fail "rc.local as a link: the line stays" || ok "rc.local as a link (Red Hat 5/6): the line is gone from the file it leads to"
grep -q 'touch /var/lock/subsys/local' "$E/etc/rc.d/rc.local" && [ -L "$E/etc/rc.local" ] && ok "rc.local as a link: the rest of the file and the link stay" || fail "rc.local as a link: the file or the link was damaged"
has "[finalize] RESULT agent-cleanup removed=1 not-found=0 refused=0 skipped=0"
# The path the agent reports on such a system: the file itself.
printf '#!/bin/sh\n/bin/sh -c x \& # hcimig-agent\n' > "$E/etc/rc.d/rc.local"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf 'rcline\t/etc/rc.d/rc.local\n')")
agent_cleanup "$E" linux > "$OUT" 2>&1
grep -q 'hcimig-agent' "$E/etc/rc.d/rc.local" && fail "rc.d/rc.local named itself: the line stays" || ok "rc.d/rc.local named itself: the line is gone"
# A link that leads out of the guest, or to another file, is not followed.
for tgt in "$T/outside/rc.local" "../../outside/rc.local" "rc.d/other" "/etc/rc.d/rc.sysinit"; do
  rm -f "$E/etc/rc.local"; printf 'keep # hcimig-agent\n' > "$T/outside/rc.local"; printf 'keep # hcimig-agent\n' > "$E/etc/rc.d/other"; printf 'keep # hcimig-agent\n' > "$E/etc/rc.d/rc.sysinit"
  ln -s "$tgt" "$E/etc/rc.local"
  AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
  OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf 'rcline\t/etc/rc.local\n')")
  agent_cleanup "$E" linux > "$OUT" 2>&1
  grep -q hcimig-agent "$T/outside/rc.local" && grep -q hcimig-agent "$E/etc/rc.d/other" && grep -q hcimig-agent "$E/etc/rc.d/rc.sysinit" && [ "$AC_REFUSED" = 1 ] && ok "rc.local as a link to $tgt: refused, nothing changed" || fail "a link to $tgt was followed (refused=$AC_REFUSED)"
done

# ------------------------------------------------------- Windows volume (NTFS)
W=$T/win
mkdir -p "$W/Users/Admin/downloads" "$W/Users/Admin/AppData/Local/HCIMIG/log-spool-0123456789ab" "$W/ProgramData/hcimig" "$W/Windows/System32" "$W/elsewhere"
echo x > "$W/Users/Admin/downloads/HCIMIG.EXE"; echo x > "$W/Users/Admin/downloads/report.docx"
echo x > "$W/Users/Admin/AppData/Local/HCIMIG/log-spool-0123456789ab/events.jsonl"
echo x > "$W/Windows/System32/cmd.exe"
ln -s "$W/elsewhere" "$W/junction"; echo x > "$W/elsewhere/hcimig.exe"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=windows [agent_system_drive]=c: [agent_paths]="$(printf '%s\n' \
  'program	C:\Users\Admin\Downloads\hcimig.exe' \
  'spool	C:\Users\Admin\AppData\Local\hcimig\log-spool-0123456789ab' \
  'dir	C:\Users\Admin\AppData\Local\hcimig' \
  'dir	C:\ProgramData\hcimig' \
  'program	D:\tools\hcimig.exe' \
  'program	\\server\share\hcimig.exe' \
  'program	C:\Windows\System32\cmd.exe' \
  'program	C:\junction\hcimig.exe' \
  'program	C:\Users\Nobody\hcimig.exe')")
agent_cleanup "$W" windows > "$OUT" 2>&1
gone "$W/Users/Admin/downloads/HCIMIG.EXE"
gone "$W/Users/Admin/AppData/Local/HCIMIG"
gone "$W/ProgramData/hcimig"
there "$W/Users/Admin/downloads/report.docx"
there "$W/Windows/System32/cmd.exe"
there "$W/elsewhere/hcimig.exe"
there "$W/ProgramData"
has 'agent cleanup: removed C:\Users\Admin\Downloads\hcimig.exe'
has 'agent cleanup: removed C:\Users\Admin\AppData\Local\hcimig\log-spool-0123456789ab'
has 'agent cleanup: removed C:\Users\Admin\AppData\Local\hcimig'
has 'agent cleanup: removed C:\ProgramData\hcimig'
has 'agent cleanup: skipped D:\tools\hcimig.exe: on drive D:, not the system volume C: (only that volume is adapted)'
has 'agent cleanup: skipped \\server\share\hcimig.exe: not a path on a local Windows volume'
has 'WARN: agent cleanup: refused C:\Windows\System32\cmd.exe: not named hcimig*'
has 'WARN: agent cleanup: refused C:\junction\hcimig.exe: its path goes through a symbolic link, which is not followed'
has 'agent cleanup: not found C:\Users\Nobody\hcimig.exe'
has '[finalize] RESULT agent-cleanup removed=4 not-found=1 refused=2 skipped=2'

# ------------------------------------- the Windows startup task (lab, round 12)
# A copied Windows keeps the task hcimig-agent registered, pointing at a
# program the cleanup removed. Its file and its registration go; another
# task and anything not named exactly hcimig-agent stay.
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"
TW=$T/task; mkdir -p "$TW/Windows/System32/config" "$TW/Windows/System32/Tasks"
echo '<Task/>' > "$TW/Windows/System32/Tasks/hcimig-agent"; echo '<Task/>' > "$TW/Windows/System32/Tasks/OtherTask"
SW=$TW/Windows/System32/config/SOFTWARE
TC='HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Schedule\TaskCache'
GA='{AAAAAAAA-1111-2222-3333-444444444444}'; GB='{BBBBBBBB-1111-2222-3333-444444444444}'
{ printf 'Windows Registry Editor Version 5.00\r\n\r\n'
  for k in 'HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft' 'HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows NT' 'HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows NT\CurrentVersion' \
           'HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Schedule' "$TC" "$TC\\Tree" "$TC\\Tasks" "$TC\\Boot" "$TC\\Plain" "$TC\\Logon"; do
    printf '[%s]\r\n\r\n' "$k"; done
  printf '[%s\\Tree\\hcimig-agent]\r\n"Id"="%s"\r\n\r\n' "$TC" "$GA"
  printf '[%s\\Tasks\\%s]\r\n"Path"="\\\\hcimig-agent"\r\n\r\n' "$TC" "$GA"
  printf '[%s\\Boot\\%s]\r\n\r\n' "$TC" "$GA"
  printf '[%s\\Tree\\OtherTask]\r\n"Id"="%s"\r\n\r\n' "$TC" "$GB"
  printf '[%s\\Tasks\\%s]\r\n"Path"="\\\\OtherTask"\r\n\r\n' "$TC" "$GB"
  printf '[%s\\Plain\\%s]\r\n\r\n' "$TC" "$GB"
} > "$T/task.reg"
python3 "$T/mkhive.py" "$SW" && hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/task.reg" 2>"$T/seed.err" \
  && ok "a SOFTWARE hive with two tasks is made" || { fail "hive not made: $(cat "$T/seed.err")"; exit 1; }
R='\Microsoft\Windows NT\CurrentVersion\Schedule\TaskCache'
key()  { hivexsh "$SW" <<<"cd $R\\$1" >/dev/null 2>&1; }
hkgone()  { key "$1" && fail "registry key still there: $1" || ok "registry key removed: $1"; }
hkthere() { key "$1" && ok "registry key kept: $1" || fail "registry key removed but must stay: $1"; }
key "Tree\\hcimig-agent" && key "Tasks\\$GA" && key "Boot\\$GA" && ok "seeded keys can be read" || fail "seeded keys not readable"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=windows [agent_system_drive]=C: [agent_paths]="$(printf '%s\n' \
  'task	hcimig-agent' \
  'task	OtherTask' \
  'task	hcimig-*' \
  'task	..\hcimig-agent')")
agent_cleanup "$TW" windows > "$OUT" 2>&1
gone "$TW/Windows/System32/Tasks/hcimig-agent"
there "$TW/Windows/System32/Tasks/OtherTask"
hkgone "Tree\\hcimig-agent"; hkgone "Tasks\\$GA"; hkgone "Boot\\$GA"
hkthere "Tree\\OtherTask"; hkthere "Tasks\\$GB"; hkthere "Plain\\$GB"; hkthere "Boot"; hkthere "Logon"
[ -e "$SW.hcimig-bak" ] && fail "the hive's backup stays" || ok "no hive backup left"
has 'agent cleanup: removed task file \Windows\System32\Tasks\hcimig-agent'
has 'agent cleanup: removed task hcimig-agent (its registration in the registry)'
has 'WARN: agent cleanup: refused task OtherTask: not the task hcimig-agent'
has 'WARN: agent cleanup: refused task hcimig-*: not the task hcimig-agent'
has 'WARN: agent cleanup: refused task ..\hcimig-agent: not the task hcimig-agent'
has '[finalize] RESULT agent-cleanup removed=2 not-found=0 refused=3 skipped=0'
# Again: nothing left to remove.
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT[agent_paths]='task	hcimig-agent'
agent_cleanup "$TW" windows > "$OUT" 2>&1
has 'agent cleanup: not found task hcimig-agent'
has '[finalize] RESULT agent-cleanup removed=0 not-found=1 refused=0 skipped=0'
# A registration whose Id names another task's entry: that entry stays.
printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\Tree\\hcimig-agent]\r\n"Id"="%s"\r\n\r\n' "$TC" "$GB" > "$T/bad.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/bad.reg" 2>/dev/null
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
agent_cleanup "$TW" windows > "$OUT" 2>&1
hkgone "Tree\\hcimig-agent"; hkthere "Tasks\\$GB"; hkthere "Plain\\$GB"
has "WARN: agent cleanup: refused task registration $GB: its path is \\OtherTask, not \\hcimig-agent"
# The task kind on a Linux copy is refused.
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]='task	hcimig-agent')
agent_cleanup "$S" linux > "$OUT" 2>&1
has 'WARN: agent cleanup: refused task hcimig-agent: not a Windows system'

# ------------------------------- every hcimig spool of the copy (lab, r142)
# The agent reports only the spool it writes itself (the service's, in
# /tmp/hcimig); the install run's spool in /root/.cache/hcimig stayed on the
# new VM after two cutovers. The sweep takes the same places as the
# source's own removal, for every home of the copied system.
L=$T/sweep
mkdir -p "$L/usr/local/sbin" "$L/etc" "$L/tmp/hcimig/log-spool-5e5e5e5e5e5e" "$L/root/.cache/hcimig/log-spool-b012b5aa838a" \
  "$L/var/tmp/hcimig/log-spool-111111111111" "$L/var/tmp/hcimig/log-spool-222222222222" "$L/home/anna/.cache/hcimig/log-spool-333333333333" \
  "$L/srv/bob/.cache/hcimig" "$L/home/carl/.cache/other" "$OUTSIDE/hcimig/log-spool-444444444444" \
  "$L/var/lib/hcimig/log-spool-666666666666" "$L/var/lib/hcimig-tools"
echo x > "$L/usr/local/sbin/hcimig"
# The service's place since the build after release 153: here a spool the
# agent did not report (an earlier service's), beside nothing else.
echo x > "$L/var/lib/hcimig/log-spool-666666666666/events.jsonl"; echo x > "$L/var/lib/hcimig-tools/install.sh"
for d in tmp/hcimig/log-spool-5e5e5e5e5e5e root/.cache/hcimig/log-spool-b012b5aa838a var/tmp/hcimig/log-spool-111111111111 home/anna/.cache/hcimig/log-spool-333333333333; do
  echo x > "$L/$d/events.jsonl"; done
echo host-1 > "$L/var/tmp/hcimig/log-spool-222222222222/reader-of-host"
echo mine > "$L/srv/bob/.cache/hcimig/notes.txt"
ln -s "$OUTSIDE/hcimig" "$L/home/carl/.cache/hcimig"
printf '%s\n' 'root:x:0:0:root:/root:/bin/bash' 'anna:x:1000:1000::/home/anna:/bin/bash' 'bob:x:1001:1001::/srv/bob/:/bin/sh' \
  'carl:x:1002:1002::/home/carl:/bin/sh' 'daemon:x:2:2::/proc:/sbin/nologin' 'odd:x:3:3::../../etc:/bin/sh' > "$L/etc/passwd"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]="$(printf '%s\n' \
  "program	/usr/local/sbin/hcimig" \
  "spool	/tmp/hcimig/log-spool-5e5e5e5e5e5e" \
  "dir	/tmp/hcimig")")
agent_cleanup "$L" linux > "$OUT" 2>&1
gone "$L/tmp/hcimig"
gone "$L/root/.cache/hcimig"
gone "$L/var/tmp/hcimig/log-spool-111111111111"
gone "$L/home/anna/.cache/hcimig"
gone "$L/var/lib/hcimig"
there "$L/var/lib/hcimig-tools/install.sh"
there "$L/var/tmp/hcimig/log-spool-222222222222"
there "$L/srv/bob/.cache/hcimig/notes.txt"
there "$L/home/carl/.cache/other"
there "$L/home/carl/.cache/hcimig"
there "$OUTSIDE/hcimig/log-spool-444444444444"
has "agent cleanup: removed /root/.cache/hcimig/log-spool-b012b5aa838a"
has "agent cleanup: removed /root/.cache/hcimig"
has "agent cleanup: removed /var/tmp/hcimig/log-spool-111111111111"
has "agent cleanup: skipped /var/tmp/hcimig/log-spool-222222222222: the log spool of a reader a Hyper-V host's service started"
has "agent cleanup: skipped /var/tmp/hcimig: it holds other files than hcimig's log spools; left"
has "agent cleanup: removed /var/lib/hcimig/log-spool-666666666666"
has "agent cleanup: removed /var/lib/hcimig"
has "agent cleanup: removed /home/anna/.cache/hcimig/log-spool-333333333333"
has "agent cleanup: removed /home/anna/.cache/hcimig"
has "agent cleanup: skipped /srv/bob/.cache/hcimig: it holds other files than hcimig's log spools; left"
grep -q 'carl' "$OUT" && fail "a link named hcimig was followed or named: $(grep carl "$OUT")" || ok "a home's hcimig that is a link is not touched"
has "[finalize] RESULT agent-cleanup removed=10 not-found=0 refused=0 skipped=3"

# Windows: the service's spool (reported) and the install run's in the
# admin's profile and in the Windows temporary folder (not reported).
V=$T/winsweep
SP='Windows/System32/config/systemprofile/AppData/Local/hcimig'
mkdir -p "$V/$SP/log-spool-aaaaaaaaaaaa" "$V/Users/Admin/AppData/Local/hcimig/log-spool-bbbbbbbbbbbb" \
  "$V/Users/Admin/AppData/Local/Temp/HCIMIG/log-spool-cccccccccccc" "$V/Windows/TEMP/Hcimig/LOG-SPOOL-dddddddddddd" \
  "$V/Users/Eve/AppData/Local/hcimig" "$V/ProgramData/hcimig" "$V/Program Files/hcimig"
echo x > "$V/$SP/log-spool-aaaaaaaaaaaa/events.jsonl"; echo x > "$V/Users/Admin/AppData/Local/hcimig/log-spool-bbbbbbbbbbbb/events.jsonl"
echo x > "$V/ProgramData/hcimig/shadows.txt"; echo x > "$V/Program Files/hcimig/hcimig.exe"
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
OPT=([agent_cleanup]=1 [agent_os]=windows [agent_system_drive]=C: [agent_paths]="$(printf '%s\n' \
  'program	C:\Program Files\hcimig\hcimig.exe' \
  'spool	C:\Windows\System32\config\systemprofile\AppData\Local\hcimig\log-spool-aaaaaaaaaaaa' \
  'dir	C:\Windows\System32\config\systemprofile\AppData\Local\hcimig' \
  'dir	C:\ProgramData\hcimig' \
  'dir	C:\Program Files\hcimig')")
agent_cleanup "$V" windows > "$OUT" 2>&1
gone "$V/$SP"
gone "$V/ProgramData/hcimig"
gone "$V/Program Files/hcimig"
gone "$V/Users/Admin/AppData/Local/hcimig"
gone "$V/Users/Admin/AppData/Local/Temp/HCIMIG"
gone "$V/Windows/TEMP/Hcimig"
gone "$V/Users/Eve/AppData/Local/hcimig"
has 'agent cleanup: removed C:\Users\Admin\AppData\Local\hcimig\log-spool-bbbbbbbbbbbb'
has 'agent cleanup: removed C:\Users\Admin\AppData\Local\hcimig'
has 'agent cleanup: removed C:\Users\Admin\AppData\Local\Temp\HCIMIG\log-spool-cccccccccccc'
has 'agent cleanup: removed C:\Windows\TEMP\Hcimig\LOG-SPOOL-dddddddddddd'
has 'agent cleanup: removed C:\Users\Eve\AppData\Local\hcimig'
has '[finalize] RESULT agent-cleanup removed=12 not-found=0 refused=0 skipped=0'

# ---------------------------------- the agent stays, not what it had noted
# The final copy reads the agent's state folder while the services it stopped
# for that copy are stopped: its copy on the new VM started them and told the
# manager, as the source, that the source serves again (lab, 2026-12-25).
fresh() { AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0; CUR=registry; }
eval "step_end() { $(sed -n '/^if \[ "$AGENT_CLEANUP_DONE" != 1 \]; then/,/^fi/p' "$FIN")
}"
K=$T/kept; N=$K/var/lib/hcimig
mkdir -p "$K/usr/local/sbin" "$K/etc/systemd/system" "$N/log-spool-777777777777" "$K/root/.cache/hcimig/log-spool-888888888888" "$K/var/tmp/hcimig/log-spool-999999999999" "$K/home/anna/.cache/hcimig/log-spool-666666666666"
echo x > "$K/usr/local/sbin/hcimig"; echo unit > "$K/etc/systemd/system/hcimig-agent.service"; printf '%s\n' root:x:0:0:root:/root:/bin/sh anna:x:1000:1000::/home/anna:/bin/sh > "$K/etc/passwd"
for f in node.json stopped-services.json stopped-services.json.new log-spool-777777777777/events.jsonl; do echo '{}' > "$N/$f"; done
echo x > "$K/root/.cache/hcimig/log-spool-888888888888/events.jsonl"; echo host-1 > "$K/var/tmp/hcimig/log-spool-999999999999/reader-of-host"
fresh; OPT=([agent_cleanup]=0)
agent_cleanup "$K" linux > "$OUT" 2>&1; [ "$CUR" = registry ] && ok "agent kept: the step that runs goes on" || fail "agent kept: later warnings belong to step $CUR"
step_end >> "$OUT" 2>&1
gone "$N/stopped-services.json"; gone "$N/stopped-services.json.new"; gone "$N/log-spool-777777777777"; gone "$K/root/.cache/hcimig/log-spool-888888888888"
there "$N/node.json"; there "$K/usr/local/sbin/hcimig"; there "$K/etc/systemd/system/hcimig-agent.service"; there "$K/var/tmp/hcimig/log-spool-999999999999/reader-of-host"; there "$K/home/anna/.cache/hcimig/log-spool-666666666666"
has 'agent cleanup: removed /var/lib/hcimig/stopped-services.json'
has '##hcimig step=agent-cleanup status=ok msg=the job keeps the agent, or nothing was installed on the source; what hcimig had noted there was removed from the copy: 4'
[ "$(grep -c 'step=agent-cleanup status=\(ok\|skip\)' "$OUT")" = 1 ] && ! grep -q 'RESULT\|WARN\|holds other files' "$OUT" && ok "agent kept: the step ends once, with no result line of a removal" || fail "agent kept: $(cat "$OUT")"
# Again, and on a system without anything of hcimig: nothing to say.
fresh; agent_cleanup "$E" linux > "$OUT" 2>&1; rm -r "$K/var/tmp/hcimig"; agent_cleanup "$K" linux >> "$OUT" 2>&1
[ ! -s "$OUT" ] && ok "nothing noted: nothing said" || fail "nothing noted: $(cat "$OUT")"
step_end > "$OUT" 2>&1; has 'step=agent-cleanup status=skip msg=not asked'
# A record or a folder that is a link is not hcimig's.
echo victim > "$OUTSIDE/stopped-services.json"; ln -s "$OUTSIDE/stopped-services.json" "$N/stopped-services.json"
mkdir -p "$T/linked/var/lib"; ln -s "$OUTSIDE" "$T/linked/var/lib/hcimig"
agent_cleanup "$K" linux > "$OUT" 2>&1; agent_cleanup "$T/linked" linux >> "$OUT" 2>&1
there "$OUTSIDE/stopped-services.json"; there "$N/stopped-services.json"
[ ! -s "$OUT" ] && ok "links are left alone" || fail "links: $(cat "$OUT")"
# The agent goes, and had not reported its state folder: the record goes too.
rm "$N/stopped-services.json" "$N/node.json"; echo '{}' > "$N/stopped-services.json"
fresh; OPT=([agent_cleanup]=1 [agent_os]=linux [agent_paths]='program	/usr/local/sbin/hcimig')
agent_cleanup "$K" linux > "$OUT" 2>&1; gone "$N"; gone "$K/usr/local/sbin/hcimig"

# Windows: also its notes on the kernel's trace and on shadow copies.
KW=$T/keptwin; N=$KW/ProgramData/hcimig
mkdir -p "$N" "$KW/$SP/log-spool-abababababab" "$KW/Users/Admin/AppData/Local/hcimig/log-spool-cdcdcdcdcdcd" "$KW/Windows/System32/Tasks" "$KW/Program Files/hcimig"
echo x > "$KW/$SP/log-spool-abababababab/events.jsonl"; echo '<Task/>' > "$KW/Windows/System32/Tasks/hcimig-agent"; echo x > "$KW/Program Files/hcimig/hcimig.exe"
for f in node.json agent.lock stopped-services.json kernel-logger-started shadowset-try.txt shadows.txt; do echo x > "$N/$f"; done
fresh; OPT=([agent_cleanup]=0)
agent_cleanup "$KW" windows > "$OUT" 2>&1; step_end >> "$OUT" 2>&1
for f in stopped-services.json kernel-logger-started shadowset-try.txt shadows.txt; do gone "$N/$f"; done
gone "$KW/$SP/log-spool-abababababab"
there "$N/node.json"; there "$KW/Users/Admin/AppData/Local/hcimig/log-spool-cdcdcdcdcdcd"; there "$KW/Windows/System32/Tasks/hcimig-agent"; there "$KW/Program Files/hcimig/hcimig.exe"
has 'agent cleanup: removed C:\ProgramData\hcimig\stopped-services.json'
has 'was removed from the copy: 5'

echo
if [ "$FAILS" -gt 0 ]; then echo "$FAILS check(s) FAILED"; cat "$OUT"; exit 1; fi
echo "all agent-cleanup checks passed"
