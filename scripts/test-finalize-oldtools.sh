#!/bin/sh
# Test the "old platform's tools" part of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# (the block between "# BEGIN oldtools" and "# END oldtools", and what
# firstboot_windows places for it) in a container:
#   scripts/test-finalize-oldtools.sh
# Windows: a directory stands in for the mounted volume, with SYSTEM and
# SOFTWARE hives made on the spot. What is checked is what is found, what
# is said, the services set to disabled, and the text of the first-start
# script and of hcimig-oldtools.ps1. The PowerShell script itself cannot run
# here: what a real Windows does with VMware's uninstaller is for the lab.
# Linux: the container itself stands in for the guest, with small packages
# made on the spot, so the guest's own dpkg really removes them (or refuses).
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  # Twice: in a plain container, where a namespace of its own is refused
  # and the guest's programs run in a plain chroot (the fallback), and in
  # one that allows namespaces, where they must run isolated.
  docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-oldtools.sh --inside || exit 1
  echo "=== again, in a container that allows namespaces"
  exec docker run --rm --privileged -e HCIMIG_TEST_ISO=1 -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-oldtools.sh --inside
fi
need="jq hivexget hivexsh hivexregedit python3 iconv dpkg-deb"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq libhivex-bin libwin-hivex-perl python3-minimal ntfs-3g attr >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/oldtools.XXXXXX); trap 'rm -rf "$T"' EXIT
FAILS=0; WARNINGS=0; CUR=registry
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qF -- "$1" "$2" && ok "$3" || fail "$3 (missing: $1)"; }
lacks(){ grep -qF -- "$1" "$2" && fail "$3 (found: $1)" || ok "$3"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; WARNINGS=$((WARNINGS+1)); }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*" >> "$T/log"; }
mark() { :; }
label_like() { :; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
eval "$(sed -n '/^ci() {/,/^}/p' "$FIN")"
eval "$(sed -n '/^edit_inplace() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
# What writes a registry file (hcimig hive) has its own test: test-finalize-winwrite.sh.
HCIMIG_BIN=$T/hcimig; printf '#!/bin/sh\ncase "$2" in settle) cp "$3" "$4"; echo clean ;; put) cat "$3" > "$4" ;; esac\n' > "$HCIMIG_BIN"; chmod +x "$HCIMIG_BIN"
for b in winwrite winvirtio guesttools oldtools; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
type win_old_tools >/dev/null 2>&1 && type linux_old_tools >/dev/null 2>&1 && type firstboot_windows >/dev/null 2>&1 && ok "the functions load on their own" || { fail "functions not found"; exit 1; }
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"

S='HKEY_LOCAL_MACHINE\SYSTEM'; W='HKEY_LOCAL_MACHINE\SOFTWARE'
# win NAME BUILD [nops]: a Windows volume. SYSTEM has the services of a
# VMware Tools install; SOFTWARE names BUILD and has an empty Uninstall key.
win() {
  local wname=$1 wbuild=$2 wps=${3:-}
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/Windows/System32/config" "$R/Windows/Temp" "$R/Windows/System32/WindowsPowerShell/v1.0"
  [ "$wps" = nops ] || echo exe > "$R/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
  H=$R/Windows/System32/config/SYSTEM; SW=$R/Windows/System32/config/SOFTWARE
  python3 "$T/mkhive.py" "$H" || fail "$1: SYSTEM hive not made"
  {
    printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\ControlSet001]\r\n\r\n[%s\\ControlSet001\\Services]\r\n\r\n' "$S" "$S"
    # name start type
    for s in "VMTools 2 10" "VGAuthService 2 10" "vm3dservice 2 10" "vmvss 3 10" "GISvc 3 10" "pvscsi 0 1" "vmxnet3ndis6 3 1" "vmci 0 1" "Spooler 2 110"; do
      set -- $s
      printf '[%s\\ControlSet001\\Services\\%s]\r\n"Start"=dword:0000000%s\r\n"Type"=dword:00000%s\r\n\r\n' "$S" "$1" "$2" "$(printf '%03d' "$3")"
    done
  } > "$T/s.reg"
  hivexregedit --merge --prefix "$S" "$H" "$T/s.reg" 2>"$T/err" || fail "$wname: SYSTEM seed: $(cat "$T/err")"
  python3 "$T/mkhive.py" "$SW" || fail "$wname: SOFTWARE hive not made"
  {
    printf 'Windows Registry Editor Version 5.00\r\n\r\n'
    for k in Microsoft 'Microsoft\Windows NT' 'Microsoft\Windows' 'Microsoft\Windows\CurrentVersion' 'Microsoft\Windows\CurrentVersion\Uninstall' Wow6432Node 'Wow6432Node\Microsoft' 'Wow6432Node\Microsoft\Windows' 'Wow6432Node\Microsoft\Windows\CurrentVersion' 'Wow6432Node\Microsoft\Windows\CurrentVersion\Uninstall'; do
      printf '[%s\\%s]\r\n\r\n' "$W" "$k"
    done
    printf '[%s\\Microsoft\\Windows NT\\CurrentVersion]\r\n"CurrentBuildNumber"="%s"\r\n\r\n' "$W" "$wbuild"
  } > "$T/sw.reg"
  hivexregedit --merge --prefix "$W" "$SW" "$T/sw.reg" 2>"$T/err" || fail "$wname: SOFTWARE seed: $(cat "$T/err")"
  FB=$R/Windows/Temp/hcimig-firstboot
}
# prog KEY NAME VERSION [wow]: one installed program.
prog() {
  local base='Microsoft\Windows\CurrentVersion\Uninstall'
  [ "${4:-}" = wow ] && base='Wow6432Node\Microsoft\Windows\CurrentVersion\Uninstall'
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\%s\\%s]\r\n"DisplayName"="%s"\r\n"DisplayVersion"="%s"\r\n"UninstallString"="MsiExec.exe /I%s"\r\n\r\n' "$W" "$base" "$1" "$2" "$3" "$1" > "$T/p.reg"
  hivexregedit --merge --prefix "$W" "$SW" "$T/p.reg" 2>"$T/err" || fail "program $2: $(cat "$T/err")"
}
# run [failed]: what fix_windows does around win_old_tools.
run() {
  : > "$T/log"; WARNINGS=0; TOOLS_SCHEDULED=""; NET_SCHEDULED=""; NETKVM_SCHEDULED=""; HW_SCHEDULED=""; VSS_SCHEDULED=""; DISKS_SCHEDULED=""
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_old_tools "$R" "$H" ControlSet001 "$REG"; soft_write "$SW"
  firstboot_windows "$R" ControlSet001 "$REG"
  if [ "${1:-}" = failed ]; then ot_flush failed; return; fi
  hivexregedit --merge --prefix "$S" "$H" "$REG" 2>"$T/err" || fail "merge: $(cat "$T/err")"
  ot_flush
}
start_of() { hivexget "$H" "\\ControlSet001\\Services\\$1" Start 2>/dev/null | tr -dc '0-9'; }
GUID='{D8A8B8F1-2A6B-4E0C-9F6A-0C1F2E3D4B5A}'

echo "--- Windows Server 2019 with VMware Tools"
win w2019 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"; prog '{11111111-2222-3333-4444-555555555555}' "Some Other Program" "1.0"
run
is "$OLDTOOLS_SCHEDULED" 1 "the uninstall is scheduled for the first start"
has 'RESULT oldtools=scheduled|VMware Tools|12.3.5.22544099|uninstalled at the first start' "$T/log" "one result line names the product and its version"
is "$(grep -c 'RESULT oldtools=' "$T/log")" 1 "exactly one result line (another program is not named)"
is "$OLDTOOLS_DISABLED" "VMTools, VGAuthService, vm3dservice" "the auto-start user-mode services are the ones disabled"
is "$(start_of VMTools)" 4 "VMTools is disabled in the hive"
is "$(start_of VGAuthService)" 4 "VGAuthService is disabled in the hive"
is "$(start_of vmvss)" 3 "a demand-start service is left as it was"
is "$(start_of pvscsi)" 0 "the storage driver is not touched"
is "$(start_of vmci)" 0 "a boot-start driver is not touched"
is "$(start_of Spooler)" 2 "a service of Windows is not touched"
[ -f "$FB/hcimig-oldtools.ps1" ] && ok "hcimig-oldtools.ps1 is placed beside the first-start script" || fail "no hcimig-oldtools.ps1"
is "$(tr -d '\r' < "$FB/hcimig-oldtools.conf")" "disabled=VMTools, VGAuthService, vm3dservice" "the script is told which services were disabled"
C=$FB/hcimig-run.cmd
has 'if exist "%FB%\hcimig-parts-done.flag" goto remove' "$C" "a start that comes during the old-tools part goes straight to it"
has 'hcimig-oldtools.ps1" <nul >> "%OTLOG%" 2>&1' "$C" "the first-start script runs the old-tools part"
rem=$(grep -n '^:remove' "$C" | cut -d: -f1); ps=$(grep -n 'hcimig-oldtools.ps1" <nul' "$C" | cut -d: -f1); del=$(grep -n 'sc delete hcimig-vmtools' "$C" | cut -d: -f1)
[ -n "$rem" ] && [ -n "$ps" ] && [ -n "$del" ] && [ "$rem" -lt "$ps" ] && [ "$ps" -lt "$del" ] && ok "it runs after every other part and before the service deletes itself" || fail "order in the first-start script (remove=$rem ps=$ps delete=$del)"
hivexget "$H" '\ControlSet001\Services\hcimig-vmtools' Start >/dev/null 2>&1 && ok "the one-time service is registered for the old-tools part alone" || fail "the one-time service is not registered"
PS=$FB/hcimig-oldtools.ps1
has '/qn /norestart REBOOT=ReallySuppress' "$PS" "the uninstall never restarts Windows"
has 'VM_LogStart|VM_CheckRequirements|VM_UninstGHIRestGuestHandle|VM_SendMsiLogToHost' "$PS" "the host-asking custom actions are the ones taken out"
is "$(grep -c 'Edit-Package' "$PS")" 2 "the installer is changed in one place only, the PowerShell of its own"
has "'hcimig-oldtools.ps1') edit \$pkg" "$PS" "that PowerShell is a second run of the same script"
has '[IO.FileShare]::None' "$PS" "the changed installer is seen to be free before the uninstall"
fr=$(grep -n 'Is-Free \$pkg' "$PS" | cut -d: -f1); ms=$(grep -n "System32.msiexec.exe" "$PS" | cut -d: -f1); [ -n "$fr" ] && [ -n "$ms" ] && [ "$fr" -lt "$ms" ] && ok "and that comes before msiexec" || fail "order: free=$fr msiexec=$ms"
has 'if ($still -eq $null) {' "$PS" "gone is gone, whatever status the uninstaller ends with"
has "/inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F'" "$PS" "its working folder is SYSTEM's and the Administrators' only"
has "Join-Path \$root 'hcimig-oldtools'" "$PS" "the working folder is not under Temp"
has 'ReparsePoint' "$PS" "a link in place of the folder or the installer is refused"
has "GetAccessRules(\$true, \$true, [Security.Principal.SecurityIdentifier])" "$PS" "the folder's permissions are read back before it is used"
has '[IO.File]::Copy($pkg, $copy, $false)' "$PS" "the copy of the installer is made new, never written over a file that is there"
has "\\\\[0-9A-Za-z]{1,40}\\.msi\$'" "$PS" "the cached installer must be a file of Windows' Installer folder"
has "'SCSIADAPTER', 'HDC', 'NET', 'DISKDRIVE'" "$PS" "a product a present disk controller or network card uses is kept"
lacks 'Get-Acl -LiteralPath' "$PS" "nothing PowerShell 2.0 does not know (Get-Acl -LiteralPath)"
[ "$(grep -c $'\r$' "$PS")" = "$(wc -l < "$PS")" ] && ok "Windows line ends throughout" || fail "hcimig-oldtools.ps1 has lines without a Windows line end"
grep -q 'token' "$PS" && fail "the script must not read the report code" || ok "the script does not read the report code"

echo "--- switched off"
win woff 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"; OPT[remove_old_tools]=0
run; OPT[remove_old_tools]=
has 'RESULT oldtools=off|VMware Tools|12.3.5.22544099|switched off' "$T/log" "found and said, not removed"
is "$OLDTOOLS_SCHEDULED$OLDTOOLS_DISABLED" "" "nothing scheduled and nothing disabled"
is "$(start_of VMTools)" 2 "VMTools keeps its automatic start"
[ -e "$FB/hcimig-oldtools.ps1" ] && fail "a script was placed although switched off" || ok "no script placed"

echo "--- nothing installed"
win wnone 17763; prog '{11111111-2222-3333-4444-555555555555}' "Some Other Program" "1.0"
run
has 'RESULT oldtools=none' "$T/log" "none is said"
lacks 'RESULT oldtools=none|' "$T/log" "the none line has no fields"
[ -e "$FB" ] && fail "a first-start folder was made for nothing" || ok "no first-start script for nothing"

echo "--- Windows Server 2003 (no uninstall there)"
win w2003 3790; prog "$GUID" "VMware Tools" "10.0.12.4448491"
run
has 'RESULT oldtools=manual|VMware Tools|10.0.12.4448491|Windows older than Vista / Server 2008 (build 3790)' "$T/log" "said as work for a person"
is "$OLDTOOLS_SCHEDULED" "" "nothing scheduled"
is "$(start_of VMTools)" 4 "its services are disabled all the same"
lacks 'sign-in process' "$T/log" "without a library of it in the sign-in process nothing is said of one"

echo "--- Windows XP / Server 2003 with a library of VMware Tools in the sign-in process"
NT="$W\\Microsoft\\Windows NT\\CurrentVersion\\Winlogon"
notify() { # seeds four entries of Winlogon\Notify and two more services of that time
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n\r\n[%s\\Notify]\r\n\r\n' "$NT" "$NT"
    printf '[%s\\Notify\\crypt32chain]\r\n"DllName"=hex(2):%s,00,00\r\n"Logoff"="ChainWlxLogoffEvent"\r\n\r\n' "$NT" "$(utf16hex crypt32.dll)"
    printf '[%s\\Notify\\Maker]\r\n"DLLName"="maker.dll"\r\n\r\n' "$NT"
    printf '[%s\\Notify\\Other Name]\r\n"DLLName"="C:\\\\Windows\\\\system32\\\\vmlogon.dll"\r\n\r\n' "$NT"
    printf '[%s\\Notify\\VMUpgradeAtShutdown]\r\n@="x"\r\n"DllName"=hex(2):%s,00,00\r\n"Shutdown"="VMUpgradeAtShutdown"\r\n"Impersonate"=dword:00000001\r\n\r\n' "$NT" "$(utf16hex VMUpgradeAtShutdownWXP.dll)"
  } > "$T/n.reg"
  hivexregedit --merge --prefix "$W" "$SW" "$T/n.reg" 2>"$T/err" || fail "Notify seed: $(cat "$T/err")"
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'
    for n in VMUpgradeHelper "VMware Physical Disk Helper Service"; do printf '[%s\\ControlSet001\\Services\\%s]\r\n"Start"=dword:00000002\r\n"Type"=dword:00000010\r\n\r\n' "$S" "$n"; done
  } > "$T/n.reg"
  hivexregedit --merge --prefix "$S" "$H" "$T/n.reg" 2>"$T/err" || fail "service seed: $(cat "$T/err")"
  for n in "maker.dll Some_Maker" "vmlogon.dll VMware,_Inc."; do printf 'CompanyName\0\0%s' "$(printf '%s' "${n#* }" | tr _ ' ')" | iconv -f UTF-8 -t UTF-16LE > "$R/Windows/System32/${n%% *}"; done
}
list() { printf 'cd %s\nls\n' "\\Microsoft\\Windows NT\\CurrentVersion\\Winlogon\\$1" | hivexsh "$SW" 2>/dev/null | sort | tr '\n' '|'; }
held() { hivexregedit --export --prefix "$W" "$SW" "\\Microsoft\\Windows NT\\CurrentVersion\\Winlogon\\$1" | tr -d '\r' | grep '^[@"]' | sort; }
win wxp 2600; prog "$GUID" "VMware Tools" "8.3.7.3827"; notify; before=$(held 'Notify\VMUpgradeAtShutdown')
run
is "$(list Notify)" "Maker|crypt32chain|" "only the entries of others are left in the list of the sign-in process"
is "$(list hcimig-Notify)" "Other Name|VMUpgradeAtShutdown|" "VMware's stand beside it"
[ -n "$before" ] && is "$(held 'hcimig-Notify\VMUpgradeAtShutdown')" "$before" "with every value as it was"
has 'taken out of the sign-in process of this Windows' "$T/log" "the record says so"
has 'Other Name (vmlogon.dll), VMUpgradeAtShutdown (VMUpgradeAtShutdownWXP.dll)' "$T/log" "and names them"
[ -f "$R/Windows/System32/vmlogon.dll" ] && ok "the file stays for VMware's uninstaller" || fail "the library was deleted"
is "$OLDTOOLS_DISABLED" "VMTools, VGAuthService, vm3dservice, VMUpgradeHelper, VMware Physical Disk Helper Service" "the services of Tools of that time are disabled too"
is "$(start_of 'VMware Physical Disk Helper Service')" 4 "also the one with spaces in its name"
has "it can stay: nothing of it runs" "$T/log" "a refused uninstall is no trouble"
is "$WARNINGS" 0 "no warning"
win wxpoff 2600; prog "$GUID" "VMware Tools" "8.3.7.3827"; notify; OPT[remove_old_tools]=0; run; OPT[remove_old_tools]=
is "$(list Notify)$(list hcimig-Notify)" "Maker|Other Name|VMUpgradeAtShutdown|crypt32chain|" "switched off: nothing is moved"
win wxpfail 2600; notify; eval "$(declare -f hive_merge | sed '1s/hive_merge/real_merge/')"; hive_merge() { HIVE_WHY="no space left"; return 1; }; run; hive_merge() { real_merge "$@"; }
has 'WARN: Windows: a library of VMware Tools in the sign-in process could not be taken out (no space left)' "$T/log" "a failure is said, with what to do on the new VM"
win w2008 6002; prog "$GUID" "VMware Tools" "8.3.7.3827"; notify; run
is "$(list hcimig-Notify)" "" "Vista / Server 2008 and later have no such list: left alone"

echo "--- no PowerShell in the system"
win wnops 6002 nops; prog "$GUID" "VMware Tools" "10.0.12.4448491"
run
has 'RESULT oldtools=manual|VMware Tools|10.0.12.4448491|this Windows has no PowerShell' "$T/log" "said as work for a person"

echo "--- Vista / Server 2008 with PowerShell 1.0 only, and with 2.0"
psreg() { # version: what the copied Windows says its PowerShell is
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\Microsoft\\PowerShell]\r\n\r\n[%s\\Microsoft\\PowerShell\\1]\r\n\r\n[%s\\Microsoft\\PowerShell\\1\\PowerShellEngine]\r\n"PowerShellVersion"="%s"\r\n\r\n' "$W" "$W" "$W" "$1" > "$T/ps.reg"
  hivexregedit --merge --prefix "$W" "$SW" "$T/ps.reg" 2>"$T/err" || fail "PowerShell version seed: $(cat "$T/err")"
}
win wps1 6002; prog "$GUID" "VMware Tools" "10.0.12.4448491"; psreg 1.0
run
has 'RESULT oldtools=manual|VMware Tools|10.0.12.4448491|this Windows has PowerShell 1.x older than 2.0' "$T/log" "PowerShell 1.0: work for a person, nothing scheduled"
lacks 'RESULT oldtools=scheduled' "$T/log" "no uninstall placed for PowerShell 1.0"
win wps1n 6002; prog "$GUID" "VMware Tools" "10.0.12.4448491"
run
has 'RESULT oldtools=manual|VMware Tools|10.0.12.4448491|this Windows has PowerShell older than 2.0' "$T/log" "Server 2008 that does not say its PowerShell version: not scheduled"
win wps2 6002; prog "$GUID" "VMware Tools" "10.0.12.4448491"; psreg 2.0
run
has 'RESULT oldtools=scheduled|VMware Tools|10.0.12.4448491|' "$T/log" "Server 2008 with PowerShell 2.0: scheduled"
win wr2 7601; prog "$GUID" "VMware Tools" "10.3.10.12406962"
run
has 'RESULT oldtools=scheduled|VMware Tools|10.3.10.12406962|' "$T/log" "Server 2008 R2 (2.0 is part of Windows): scheduled without asking the registry"

echo "--- the reporter of the first start on PowerShell 1.0 and 2.0"
upcase() { # name version [nops] [build]: a Server 2008 with a first-start script and a report code
  win "$1" "${4:-6002}" "${3:-}"; [ -n "$2" ] && psreg "$2"
  : > "$T/log"; WARNINGS=0; TOOLS_SCHEDULED=""; NET_SCHEDULED=1; NETKVM_SCHEDULED=""; HW_SCHEDULED=""; VSS_SCHEDULED=""; DISKS_SCHEDULED=""; OLDTOOLS_SCHEDULED=""
  OPT[tools_report_token]=0123456789abcdef0123456789abcdef; OPT[tools_report_job]=j1; OPT[tools_report_url]=https://192.0.2.1:8443
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  firstboot_windows "$R" ControlSet001 "$REG"
  unset 'OPT[tools_report_token]' 'OPT[tools_report_job]' 'OPT[tools_report_url]'
}
upcase wup1 1.0
[ -e "$FB/hcimig-run.cmd" ] && ok "PowerShell 1.0: the first-start script is still placed" || fail "PowerShell 1.0: no first-start script"
[ ! -e "$FB/report.conf" ] && [ ! -e "$FB/hcimig-report.ps1" ] && ok "PowerShell 1.0: no reporter and no report code in the system" || fail "PowerShell 1.0: a reporter was placed"
lacks ' up 0 na' "$FB/hcimig-run.cmd" "PowerShell 1.0: the script does not try to report"
lacks 'reports to the manager (' "$T/log" "PowerShell 1.0: the record does not say a reporter was placed (the manager takes the code back)"
# With hcimig's own program for that age of Windows in the image, it writes
# the report itself: PowerShell 1.0, and none at all (Vista).
mkdir -p "$T/progs"; echo new > "$T/progs/windows-386"; echo nt60 > "$T/progs/windows60-386"; echo new64 > "$T/progs/windows-amd64"; echo nt6064 > "$T/progs/windows60-amd64"
TOOLS_REPORT_PROGS=$T/progs
for c in "PowerShell 1.0" "no PowerShell"; do
  if [ "$c" = "no PowerShell" ]; then upcase wup4 "" nops; else upcase wup3 1.0; fi
  grep -q nt60 "$FB/hcimig-report.exe" && [ -e "$FB/report.conf" ] && [ ! -e "$FB/hcimig-report.ps1" ] && ok "${c}: hcimig's own program, the build for this Windows, and no script" || fail "$c: $(ls "$FB")"
  has 'if exist "%FB%\hcimig-report.exe" set REP="%FB%\hcimig-report.exe" self' "$FB/hcimig-run.cmd" "$c: the program writes the report"
  tr -d '\r' < "$FB/hcimig-run.cmd" | grep -qxF '%REP% up 0 na na na <nul >> "%LOG%" 2>&1' && ok "$c: the system says that it is up, without asking for PowerShell" || fail "$c: no up line"
  has 'reports to the manager (' "$T/log" "$c: the record says a reporter is there"
done
OPT[tools_report_look]=1; upcase wup5 1.0; unset 'OPT[tools_report_look]'
lacks '" look "' "$FB/hcimig-run.cmd" "before Windows 7: the open ports are not said, its program cannot"
is "$TOOLS_LOOK" "" "before Windows 7: and it is not promised"
upcase wup2 2.0
[ -e "$FB/report.conf" ] && [ -e "$FB/hcimig-report.ps1" ] && ok "PowerShell 2.0: the reporter is placed" || fail "PowerShell 2.0: no reporter"
has ' up 0 na' "$FB/hcimig-run.cmd" "PowerShell 2.0: the script reports that the system is up"
has 'if not "%OWN%"=="failed" if exist "%FB%\report.conf"' "$FB/hcimig-run.cmd" "the reporter is not started when the folder's rights could not be set"
has 'first start: the new system reports to the manager (' "$T/log" "PowerShell 2.0: the record says so"


echo "--- the reporter of XP and Server 2003, whose icacls (if any) cannot limit who reads the report code"
CONF='if not "%OWN%"=="none" if exist "%FB%\report.conf" icacls "%FB%\report.conf" /inheritance:r /grant:r *S-1-5-18:F *S-1-5-32-544:F >nul 2>&1 || del /f /q "%FB%\report.conf" >nul 2>&1'
GONE='if "%OWN%"=="none" if not "%OFF%"=="ok" if exist "%FB%\report.conf" del /f /q "%FB%\report.conf" >nul 2>&1'
upcase wup03n "" nops 3790 # the test's folder is no NTFS: its rights cannot be set
[ ! -e "$FB/report.conf" ] && [ ! -e "$FB/hcimig-report.exe" ] && [ -e "$FB/hcimig-run.cmd" ] && ok "rights not set offline: no report code in the system" || fail "rights not set offline: $(ls "$FB")"
lacks ' up 0 na' "$FB/hcimig-run.cmd" "rights not set offline: the script does not try to report"
lacks 'reports to the manager (' "$T/log" "rights not set offline: the record does not announce a report"
win_lock_tree() { WIN_LOCK=stand-in; }
upcase wup03 "" nops 3790
eval "$(sed -n '/^win_lock_tree() {/,/^}/p' "$FIN")"
grep -q nt60 "$FB/hcimig-report.exe" && [ -e "$FB/report.conf" ] && ok "rights set offline: the program for this Windows and the report code are there" || fail "rights set offline: $(ls "$FB")"
has 'first start: the new system reports to the manager (' "$T/log" "rights set offline: the record announces the report"
RUNT=$(tr -d '\r' < "$FB/hcimig-run.cmd")
printf '%s\n' "$RUNT" | grep -qxF 'set OFF=ok' && printf '%s\n' "$RUNT" | grep -qxF "$GONE" && printf '%s\n' "$RUNT" | grep -qxF "$CONF" && ok "the code stays where the adaptation set its rights, without icacls" || fail "report.conf lines: $(printf '%s\n' "$RUNT" | grep 'report.conf')"
[ "$(printf '%s\n' "$RUNT" | grep 'icacls "%FB%\\report.conf"' | grep -vc '^if not "%OWN%"=="none" ')" = 0 ] && ok "no icacls line on it is run there" || fail "icacls is still run: $(printf '%s\n' "$RUNT" | grep icacls)"

echo "--- a first-start folder the source already held (planted by a user of the source)"
win wplant 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"
mkdir -p "$R/Windows/Temp/HCIMIG-FirstBoot" "$R/Windows/Temp/hcimig-firstboot" "$T/outside-fb"
echo x > "$R/Windows/Temp/HCIMIG-FirstBoot/hcimig-parts-done.flag"; echo 'net user evil /add' > "$R/Windows/Temp/HCIMIG-FirstBoot/hcimig-run.cmd"
echo x > "$R/Windows/Temp/hcimig-firstboot/hcimig-parts-done.flag"; echo 'net user evil /add' > "$R/Windows/Temp/hcimig-firstboot/hcimig-net.cmd"
echo keep > "$T/outside-fb/mine.txt"; ln -s "$T/outside-fb" "$R/Windows/Temp/Hcimig-Firstboot"
echo "of the move before" > "$R/Windows/Temp/hcimig-vmtools.log"; echo mine > "$R/Windows/Temp/hcimig-own.log"
run
[ ! -e "$R/Windows/Temp/hcimig-vmtools.log" ] && [ "$(cat "$R/Windows/Temp/hcimig-vmtools.log.before" 2>/dev/null)" = "of the move before" ] && [ -e "$R/Windows/Temp/hcimig-own.log" ] && ok "the log of an earlier migration is set aside, another file is not" || fail "the logs: $(ls "$R/Windows/Temp")"
mkdir -p "$T/lx/var/log" "$T/lx/var/lib/hcimig-tools" "$T/lx/etc"; echo "of the move before" > "$T/lx/var/log/hcimig-vmtools.log"
( eval "$(sed -n '/^log_aside() {/p;/^first_fresh() {/,/^}/p' "$FIN")"; log() { :; }; first_fresh "$T/lx" )
[ ! -e "$T/lx/var/log/hcimig-vmtools.log" ] && [ "$(cat "$T/lx/var/log/hcimig-vmtools.log.before" 2>/dev/null)" = "of the move before" ] && [ ! -e "$T/lx/var/lib/hcimig-tools" ] && ok "a Linux: so is its log" || fail "a Linux: $(ls "$T/lx/var/log")"
is "$(find "$R/Windows/Temp" -maxdepth 1 -iname hcimig-firstboot | wc -l | tr -d ' ')" 1 "one folder of that name is left, in whatever capitals the source had others"
[ -d "$FB" ] && [ ! -L "$FB" ] && ok "it is a plain new folder" || fail "the first-start folder is not a plain folder"
[ ! -e "$FB/hcimig-parts-done.flag" ] && ok "the planted flag is gone" || fail "the planted flag is still there"
[ ! -e "$FB/hcimig-net.cmd" ] && ok "a planted part is gone" || fail "a planted hcimig-net.cmd is still there"
lacks 'net user evil' "$FB/hcimig-run.cmd" "the script is hcimig's own"
[ "$(cat "$T/outside-fb/mine.txt" 2>/dev/null)" = keep ] && ok "a link of that name was removed, not followed" || fail "the link was followed: the file outside is gone"
has 'already held a folder named hcimig-firstboot' "$T/log" "the record says a folder was found and removed"
# The script: owner and rights of the folder before anything in it is called.
first=$(grep -n -m1 -E '^(call |if exist .* (goto|call) |.*\.cmd|.*\.ps1)' "$FB/hcimig-run.cmd" | cut -d: -f1)
own1=$(grep -n -m1 'icacls "%FB%" /setowner \*S-1-5-32-544 /T' "$FB/hcimig-run.cmd" | cut -d: -f1)
own2=$(grep -n -m1 'icacls "%FB%" /inheritance:r /grant:r \*S-1-5-18:(OI)(CI)F \*S-1-5-32-544:(OI)(CI)F' "$FB/hcimig-run.cmd" | cut -d: -f1)
own3=$(grep -n -m1 'icacls "%FB%\\\*" /reset /T' "$FB/hcimig-run.cmd" | cut -d: -f1)
ownr=$(grep -n -m1 'icacls "%FB%" /reset /T' "$FB/hcimig-run.cmd" | cut -d: -f1)
[ -n "$ownr" ] && [ "${own1:-0}" -lt "$ownr" ] && [ "$ownr" -lt "${own2:-0}" ] && ok "entries of the folder's own for others are taken away first (/reset before /inheritance:r)" || fail "no /reset of the folder between its owner and its rights ($own1 $ownr $own2)"
tbr=$(grep -n -m1 'icacls "%TB%" /reset /T' "$FB/hcimig-run.cmd" | cut -d: -f1); tb2=$(grep -n -m1 'icacls "%TB%" /inheritance:r' "$FB/hcimig-run.cmd" | cut -d: -f1)
[ "${tbr:-0}" -lt "${tb2:-0}" ] && ok "the same for the tools folder, when the script handles one" || [ -z "$tb2" ] || fail "no /reset of the tools folder before its rights ($tbr $tb2)"
[ -n "$own1" ] && [ -n "$own2" ] && [ -n "$own3" ] && [ "$own1" -lt "$own2" ] && [ "$own2" -lt "$own3" ] && ok "owner first, then the folder's rights, then every file in it" || fail "ownership lines missing or out of order ($own1 $own2 $own3)"
[ -n "$first" ] && [ "$own3" -lt "$first" ] && ok "before the first line that calls or tests a file of the folder (line $first)" || fail "a file of the folder is used at line $first, before the rights are set (line $own3)"
has 'if "%OWN%"=="failed" goto otdone' "$FB/hcimig-run.cmd" "the uninstall is not started when the rights could not be set"
lacks '^if exist "%FB%\\hcimig-parts-done.flag" goto remove' <(sed -n "1,${own3}p" "$FB/hcimig-run.cmd") "the flag is looked at only after the rights are set"
# The tools copy: the same.
mkdir -p "$R/Windows/Temp/hcimig-vmtools"; echo x > "$R/Windows/Temp/hcimig-vmtools/hcimig-started.flag"; echo evil > "$R/Windows/Temp/hcimig-vmtools/VMOptimizationTools.exe"
win_fresh_dir "$R/Windows" hcimig-vmtools >> "$T/log" 2>&1 && [ -z "$(ls -A "$WIN_DIR")" ] && ok "a tools folder the source held is made new and empty" || fail "the tools folder was reused: $(ls -A "$R/Windows/Temp/hcimig-vmtools")"
echo mine > "$WIN_DIR/installer"; win_fresh_dir "$R/Windows" hcimig-vmtools >> "$T/log" 2>&1
[ "$(cat "$WIN_DIR/installer" 2>/dev/null)" = mine ] && ok "the same run does not wipe what it wrote itself" || fail "a second call in one run wiped the folder"

echo "--- two Windows volumes in one run (both mounted at the same path)"
win wtwo 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"; win_volume_begin; run
[ -f "$FB/hcimig-run.cmd" ] && ok "the first one gets its script" || fail "first volume: no script"
win wtwo 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"
mkdir -p "$FB"; echo x > "$FB/hcimig-parts-done.flag"; echo evil > "$FB/hcimig-net.cmd"; win_volume_begin; run
[ -f "$FB/hcimig-run.cmd" ] && [ ! -e "$FB/hcimig-parts-done.flag" ] && [ ! -e "$FB/hcimig-net.cmd" ] && ok "what was planted on the second is gone" || fail "second volume: the planted folder was taken for hcimig's own: $(ls -A "$FB")"
win wtwo 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"; win_volume_begin; run
[ -f "$FB/hcimig-run.cmd" ] && ok "another without the folder gets its script" || fail "third volume: no script"
sed -n '/^fix_windows() {/,/^}/p' "$FIN" | sed -n '1,4p' | grep -q win_volume_begin && ok "every volume starts that way" || fail "fix_windows does not begin with win_volume_begin"

echo "--- owner and rights of the folder, set offline"
has 'key=folder_rights msg=not set offline' "$T/log" "a file system that cannot hold them: said"
has 'set OFF=no' "$FB/hcimig-run.cmd" "and the script knows"
has 'if "%OWN%"=="failed" if "%OFF%"=="no" set PARTS=' "$FB/hcimig-run.cmd" "neither offline nor by icacls: no part of the folder is run"
if [ "${HCIMIG_TEST_ISO:-}" = 1 ] && command -v ntfs-3g >/dev/null; then
  truncate -s 64M "$T/n.img"; mkfs.ntfs -F -Q "$T/n.img" >/dev/null 2>&1; mkdir -p "$T/ntfs"
  if ntfs-3g -o rw "$T/n.img" "$T/ntfs" 2>"$T/err"; then
    cp -r "$R/." "$T/ntfs/"; rm -rf "$T/ntfs/Windows/Temp/hcimig-firstboot"
    R=$T/ntfs; H=$R/Windows/System32/config/SYSTEM; SW=$R/Windows/System32/config/SOFTWARE; FB=$R/Windows/Temp/hcimig-firstboot
    win_volume_begin; run
    has 'key=folder_rights msg=set offline and read back (system.ntfs_acl)' "$T/log" "a real NTFS volume: set and read back"
    umount "$T/ntfs"; ntfs-3g -o rw "$T/n.img" "$T/ntfs"
    is "$(find "$FB" -exec getfattr -h -e hex -n system.ntfs_acl {} + 2>/dev/null | grep '=0x' | sort -u | wc -l | tr -d ' ')" 2 "after a new mount every file and the folder still have hcimig's rights, and no other"
    find "$FB" -exec getfattr -h -e hex -n system.ntfs_acl {} + 2>/dev/null | grep -q 010100000000000100000000 && fail "Everyone has rights on a file of the folder" || ok "nothing there is open to Everyone"
    has 'set OFF=ok' "$FB/hcimig-run.cmd" "the script is told it was done"
    is "$(grep -c $'\r$' "$FB/hcimig-run.cmd")" "$(wc -l < "$FB/hcimig-run.cmd" | tr -d ' ')" "its line ends stay Windows'"
    umount "$T/ntfs"
  else fail "the NTFS volume could not be mounted: $(cat "$T/err")"; fi
fi

echo "--- the registry could not be changed"
win wfail 17763; prog "$GUID" "VMware Tools" "12.3.5.22544099"
run failed
has 'RESULT oldtools=manual|VMware Tools|12.3.5.22544099|the registry could not be changed' "$T/log" "a scheduled uninstall is not claimed when the service is not registered"
lacks 'RESULT oldtools=scheduled' "$T/log" "no scheduled line"
has 'the services named above are not disabled' "$T/log" "and the record does not claim services were disabled"

echo "--- Nutanix: the tools named, the drivers never"
win wntx 17763; prog '{AAAAAAAA-2222-3333-4444-555555555555}' "Nutanix Guest Tools" "2.1.5"; prog '{BBBBBBBB-2222-3333-4444-555555555555}' "Nutanix VirtIO" "1.2.3"; prog '{CCCCCCCC-2222-3333-4444-555555555555}' "Nutanix VM Mobility" "1.1.7"
run
has 'RESULT oldtools=manual|Nutanix Guest Tools|2.1.5|hcimig does not uninstall it' "$T/log" "Nutanix Guest Tools is named as work for a person"
has 'KEEP "Nutanix VirtIO" and "Nutanix VM Mobility"' "$T/log" "the line says which packages must stay"
is "$(grep -c 'RESULT oldtools=' "$T/log")" 1 "the driver packages are not listed as old tools"
is "$OLDTOOLS_SCHEDULED" "" "nothing of Nutanix's is uninstalled by hcimig"

echo "--- a 32-bit entry, and other products"
win wwow 9600; prog "$GUID" "VMware Tools" "11.3.5" wow; prog '{DDDDDDDD-2222-3333-4444-555555555555}' "Oracle VM VirtualBox Guest Additions 7.0.14" "7.0.14.161095"; prog '{EEEEEEEE-2222-3333-4444-555555555555}' "XenServer VM Tools" "9.3.3"
run
has 'RESULT oldtools=scheduled|VMware Tools|11.3.5|' "$T/log" "VMware Tools is found in the 32-bit list too"
has 'RESULT oldtools=manual|VirtualBox Guest Additions|7.0.14.161095|' "$T/log" "VirtualBox additions are named"
has 'RESULT oldtools=manual|Xen guest tools (Citrix, XenServer, XCP-ng)|9.3.3|' "$T/log" "Xen tools are named"
win wxcp 17763; prog '{EEEEEEEE-2222-3333-4444-666666666666}' "XCP-ng Windows Management Agent" "9.0.9030"; prog '{EEEEEEEE-2222-3333-4444-777777777777}' "AWS PV Drivers" "8.4.3"; run
has 'RESULT oldtools=manual|Xen guest tools (Citrix, XenServer, XCP-ng)|9.0.9030|' "$T/log" "the agent of XCP-ng is named"
has 'RESULT oldtools=manual|AWS PV Drivers (Amazon EC2)|8.4.3|' "$T/log" "Amazon's drivers are named"

echo "--- text of the guest never becomes a line of the record"
win wbad 17763; prog "$GUID" "VMware Tools" '9.9 RESULT virtio=yes ##hcimig step=x|a|b'
run
lacks 'RESULT virtio=yes' "$T/log" "a version cannot say another result"
lacks '##hcimig step=x' "$T/log" "a version cannot say a step line"
is "$(grep -c 'RESULT oldtools=scheduled|VMware Tools|9.9RESULTvirtioyes' "$T/log")" 1 "the version is cut down to plain characters"
is "$(ot_line "$(printf 'a\nRESULT x=1|b\t##hcimig step=y')")" 'a RESULT_x=1 b #hcimig step=y' "a tool's answer is one harmless line"

echo "--- the reporter knows the old-tools events"
tools_report_ps1 > "$T/rep.ps1"
lacks 'Add-Content' "$T/rep.ps1" "the reporter does not open the log the first-start script holds open"
has 'function Note([string]$t) { try { [Console]::Out.WriteLine(' "$T/rep.ps1" "it says its line on the output that goes into that log"
lacks '$ev 0 $status $stage | Out-Null' "$PS" "and the old-tools script passes that line on"
has "if (\$env:HCIMIG_REP_LOG) { \$log = \$env:HCIMIG_REP_LOG }" "$T/rep.ps1" "the reporter reads the log it is told"
has "elseif (\$Event -like 'old-*')" "$T/rep.ps1" "its seconds come from the old-tools part"

# ---------------------------------------------------------------------------
echo "--- Linux: packages (this container stands in for the guest)"
R=/
mkdeb() { # name version depends file...
  local n=$1 v=$2 dep=$3 d; shift 3
  d=$T/deb-$n; rm -rf "$d"; mkdir -p "$d/DEBIAN"
  printf 'Package: %s\nVersion: %s\nArchitecture: all\nMaintainer: test <test@example.invalid>\nDescription: test\n' "$n" "$v" > "$d/DEBIAN/control"
  [ -n "$dep" ] && printf 'Depends: %s\n' "$dep" >> "$d/DEBIAN/control"
  for f in "$@"; do mkdir -p "$d$(dirname "$f")"; echo x > "$d$f"; done
  dpkg-deb -b "$d" "$T/$n.deb" >/dev/null 2>&1 && dpkg -i "$T/$n.deb" >/dev/null 2>&1 || fail "test package $n not installed"
}
lrun() { : > "$T/log"; WARNINGS=0; linux_old_tools /; }
# The container image has a service answer file of its own; a guest
# without one is what the removal has to leave as it found it.
rm -f /usr/sbin/policy-rc.d
lrun
has 'RESULT oldtools=none' "$T/log" "a system without any: none"

mkdeb open-vm-tools 2:12.3.5-3 "" /usr/bin/vmtoolsd
mkdeb open-vm-tools-desktop 2:12.3.5-3 "open-vm-tools" /usr/share/doc/ovt-desktop/x
mkdeb hcimig-test-needs 1.0 "open-vm-tools" /usr/share/doc/hcimig-test-needs/x
lrun
has 'RESULT oldtools=kept|open-vm-tools|2:12.3.5-3|another installed package needs it' "$T/log" "a package another one needs stays"
has 'hcimig-test-needs' "$T/log" "the line names what needs it"
dpkg-query -W -f '${Status}' open-vm-tools 2>/dev/null | grep -q 'ok installed' && ok "nothing was removed" || fail "open-vm-tools was removed although needed"
[ -e /usr/sbin/policy-rc.d ] && fail "the service answer file was left behind" || ok "no service answer file left behind"
# A link the guest has at that path is not written through, and stays.
ln -s /tmp/ot-planted /usr/sbin/policy-rc.d; lrun
[ -L /usr/sbin/policy-rc.d ] && [ ! -e /tmp/ot-planted ] && ok "a link at the answer file's path is neither followed nor removed" || fail "the link at policy-rc.d was followed or removed"
rm -f /usr/sbin/policy-rc.d /tmp/ot-planted

dpkg --remove hcimig-test-needs >/dev/null 2>&1
OPT[remove_old_tools]=0; lrun; OPT[remove_old_tools]=
has 'RESULT oldtools=off|open-vm-tools||switched off' "$T/log" "switched off: found and said"
dpkg-query -W -f '${Status}' open-vm-tools 2>/dev/null | grep -q 'ok installed' && ok "switched off: nothing removed" || fail "removed although switched off"

lrun
has 'RESULT oldtools=removed|open-vm-tools|2:12.3.5-3|packages removed with the system'"'"'s own dpkg: open-vm-tools open-vm-tools-desktop' "$T/log" "the packages are removed by the guest's own dpkg"
dpkg-query -W -f '${Status}' open-vm-tools 2>/dev/null | grep -q 'ok installed' && fail "open-vm-tools is still installed" || ok "open-vm-tools is gone"
dpkg-query -W -f '${Status}' open-vm-tools-desktop 2>/dev/null | grep -q 'ok installed' && fail "open-vm-tools-desktop is still installed" || ok "open-vm-tools-desktop is gone"
[ -e /usr/bin/vmtoolsd ] && fail "its files are still there" || ok "its files are gone"
is "$WARNINGS" 0 "no warning for a removal that worked"
[ -e /usr/sbin/policy-rc.d ] && fail "the service answer file was left behind" || ok "no service answer file left behind"

echo "--- Linux: where a guest's program runs"
seen=$(guest_run 20 sh -c 'printf "dev=%s net=%s first=%s in=%s" "$(ls /dev | sort | tr "\n" ,)" "$(grep -c : /proc/net/dev)" "$(cat /proc/1/comm)" "$(cat 2>/dev/null | wc -c)"')
mkdir -p /run/hcimig; echo secret > /run/hcimig/config
can=$(guest_run 20 sh -c 'mknod /tmp/ot-node b 8 0 2>/dev/null && echo -n "mknod "; mount -t tmpfs none /mnt 2>/dev/null && echo -n "mount "; touch /sys/ot-x 2>/dev/null && echo -n "sys-write "; ls /proc/1/root/ >/dev/null 2>&1 && echo -n "starter-root "; cat /proc/1/root/run/hcimig/config 2>/dev/null; mkdir -p /tmp/ot-esc; perl -e "chroot(q(/tmp/ot-esc)) and print q(chroot-again )"; echo x | cat /dev/stdin >/dev/null 2>&1 && echo -n "stdin-link"'; rm -rf /tmp/ot-node /tmp/ot-esc)
if [ "${HCIMIG_TEST_ISO:-}" = 1 ]; then
  is "$GUEST_ISO" 1 "this container allows namespaces"
  is "$seen" "dev=fd,full,null,random,stderr,stdin,stdout,tty,urandom,zero, net=1 first=bash in=0" "isolated: six plain devices and the links to its own open files, no network card but its own loopback, process numbers of its own (the first process is its own starter, not this test), nothing to read"
  [ -e /dev/full ] && [ "$(ls /dev | wc -l)" -gt 6 ] && ok "the mounts made for it are gone afterwards" || fail "the guest's /dev was left changed: $(ls /dev | tr '\n' ' ')"
  lacks 'run in a plain chroot' "$T/log" "no fallback was needed"
  GUEST_ISO=""; GUEST_DROP=""; guest_run_probe
  has '##hcimig step=oldtools status=fact key=guest_run msg=isolated, rights taken' "$T/log" "the record says which way the guest's programs ran"
  is "$GUEST_DROP" "$GUEST_DROP_SET" "the rights a removal never needs are taken"
  is "$can" "stdin-link" "it cannot make a device node, mount, write under /sys, change root again (the way out), or reach the root of its starter and the boot image's /run/hcimig through /proc; /dev/stdin works"
  capb=$(guest_run 20 sh -c 'grep "^CapBnd" /proc/self/status; grep "^CapPrm" /proc/self/status' | awk '{print $2}' | tr '\n' ' ')
  cp0=$(cat /proc/sys/kernel/core_pattern)
  kern=$(guest_run 20 sh -c 'v=$(cat /proc/sys/kernel/core_pattern); ( printf "%s" "$v" > /proc/sys/kernel/core_pattern ) 2>/dev/null && echo -n "core_pattern "; ( : >> /proc/sysrq-trigger ) 2>/dev/null && echo -n "sysrq "; [ "$(head -c 4 /proc/kcore 2>/dev/null | wc -c)" = 0 ] || echo -n "kcore "; echo end')
  is "$kern" end "it cannot change the running kernel's settings (core_pattern, sysrq-trigger) or read its memory"
  is "$(cat /proc/sys/kernel/core_pattern)" "$cp0" "core_pattern is what it was"
  byh=$(guest_run 20 perl -e 'my ($n,$o) = `uname -m` =~ /x86_64/ ? (303,304) : (264,265); my $h = pack("Ii", 128, 0) . ("\0" x 128); my $m = pack("i", 0); my $p = "/etc/passwd"; my $z = 0; my $at = -100; my $r = syscall($n, $at, $p, $h, $m, $z); open(my $f, "<", "/etc") or die; my $fd = fileno($f); $r = syscall($o, $fd, $h, $z); print $r == -1 && $!{EPERM} ? "refused" : "r=$r $!";' 2>&1)
  is "$byh" refused "it cannot open a file by its handle, past every path"
  mkdir -p "$T/noproc/dev" "$T/noproc/sys"; ln -s /etc "$T/noproc/proc"
  GUEST_ISO=""; R=$T/noproc; guest_run_probe; guest_run 20 sh -c : 2>/dev/null; is "$?:$GUEST_ISO" "125:2" "a guest whose /proc is a link: nothing of it is run, in any way"
  has 'key=guest_run msg=not run' "$T/log" "and the record says so"
  mkdir -p "$T/noproc/usr/bin"; echo x > "$T/noproc/usr/bin/vmtoolsd"; : > "$T/log"; linux_old_tools "$T/noproc"
  has 'RESULT oldtools=manual|open-vm-tools||nothing of this system could be run safely' "$T/log" "its tools are left to a person"
  R=/; GUEST_ISO=""; guest_run_probe
  is "$capb" "$(guest_run 20 sh -c 'grep "^CapBnd" /proc/self/status' | awk '{print $2}') $(guest_run 20 sh -c 'grep "^CapBnd" /proc/self/status' | awk '{print $2}') " "a program it starts has no more rights than that set allows"
  case "$(guest_run 20 sh -c 'grep "^CapBnd" /proc/self/status' | awk '{print $2}')" in *ffffffffff) fail "nothing was taken from the set of rights" ;; *) ok "the set of rights is smaller than the system account's" ;; esac
else
  is "$GUEST_ISO" 0 "this container refuses namespaces: the fallback is what runs"
  GUEST_ISO=""; guest_run_probe
  has '##hcimig step=oldtools status=fact key=guest_run msg=plain chroot' "$T/log" "the record says the plain way ran"
  case "$seen" in *" in=0") ok "plain chroot: still nothing to read from" ;; *) fail "plain chroot: $seen" ;; esac
fi

echo "--- Linux: a tar install, by its own uninstaller"
tar_install() { # body of the uninstaller
  mkdir -p /etc/vmware-tools; echo 'answer X yes' > /etc/vmware-tools/locations
  printf '#!/bin/sh\n%s\n' "$1" > /usr/bin/vmware-uninstall-tools.pl; chmod 0755 /usr/bin/vmware-uninstall-tools.pl
}
tar_install 'cp /etc/vmware-tools/locations /tmp/locations.seen; [ -t 0 ] && echo terminal > /tmp/stdin.seen; rm -rf /etc/vmware-tools /usr/bin/vmware-uninstall-tools.pl; exit 0'
lrun
has 'RESULT oldtools=removed|VMware Tools (tar install)||by its own /usr/bin/vmware-uninstall-tools.pl' "$T/log" "removed by its own uninstaller"
is "$(grep -c '^remove_answer RESTORE_RAMDISK_' /tmp/locations.seen 2>/dev/null)" 3 "it was told not to make every ramdisk again"
[ -e /tmp/stdin.seen ] && fail "the uninstaller had a terminal to ask on" || ok "the uninstaller has nothing to read from"

lacks 'left behind by the uninstaller' "$T/log" "nothing stayed: nothing is said"

mkdir -p /etc/selinux/targeted/contexts/files /etc/selinux/targeted/active/modules/400/permissive_vmtools_t /var/lib/vmware/VGAuth
printf '/usr/sbin/vmtoolsd    system_u:object_r:vmtools_exec_t:s0\n' > /etc/selinux/targeted/contexts/files/file_contexts.local
tar_install 'rm -rf /etc/vmware-tools /usr/bin/vmware-uninstall-tools.pl; exit 0'
lrun
has 'left behind by the uninstaller, not removed by hcimig: SELinux file contexts of the tools; SELinux policy module permissive_vmtools_t; /var/lib/vmware' "$T/log" "what the uninstaller leaves is named"
has 'key=left_behind msg=SELinux file contexts' "$T/log" "and is in the record"
[ -d /var/lib/vmware/VGAuth ] && [ -s /etc/selinux/targeted/contexts/files/file_contexts.local ] && ok "and stays as it is" || fail "something was removed"
rm -rf /etc/selinux/targeted /var/lib/vmware

tar_install 'echo "Unable to do it" >&2; exit 3'
lrun
has 'RESULT oldtools=failed|VMware Tools (tar install)||its own uninstaller ended with status 3 (Unable to do it)' "$T/log" "a failed uninstaller is said, with its last line"
is "$WARNINGS" 1 "and it is a warning"

tar_install 'sleep 30'
HCIMIG_OT_LIMIT=2; OT_LIMIT=2; t0=$(date +%s); lrun; t1=$(date +%s); OT_LIMIT=900
has 'RESULT oldtools=failed|VMware Tools (tar install)||its own uninstaller ended with status 124' "$T/log" "an uninstaller that does not end is stopped"
[ $((t1 - t0)) -lt 20 ] && ok "the time limit holds ($((t1 - t0)) s)" || fail "the time limit did not hold ($((t1 - t0)) s)"
rm -rf /etc/vmware-tools /usr/bin/vmware-uninstall-tools.pl

echo "--- Linux: package sources at vmware.com"
mkdir -p /etc/yum.repos.d
printf '[vmware-tools]\nname=VMware Tools\nbaseurl=http://packages.vmware.com/tools/esx/5.1/rhel6/x86_64\nenabled=1\ngpgcheck=1\n' > /etc/yum.repos.d/vmware-tools.repo
printf '[base]\nbaseurl=http://mirror.example.invalid/os\nenabled=1\n[x]\nbaseurl=https://packages.vmware.com/x\nenabled=1\n' > /etc/yum.repos.d/mixed.repo
mkdeb open-vm-tools 2:12.3.5-3 "" /usr/bin/vmtoolsd
lrun
grep -q '^enabled=0' /etc/yum.repos.d/vmware-tools.repo && ok "a source that is only vmware.com is switched off" || fail "vmware-tools.repo still enabled"
is "$(grep -c '^enabled=1' /etc/yum.repos.d/mixed.repo)" 2 "a file with other sources is left alone"
sed -i 's/^enabled=0/enabled=1/' /etc/yum.repos.d/vmware-tools.repo; mkdeb open-vm-tools 2:12.3.5-3 "" /usr/bin/vmtoolsd
was=$(declare -f free_bytes); free_bytes() { echo 0; }; lrun; eval "$was"
is "$(grep -c '^enabled=1' /etc/yum.repos.d/vmware-tools.repo)" 1 "no room for its new text: the source stays as it is"
has '/etc/yum.repos.d/vmware-tools.repo could not be changed' "$T/log" "and that is said"
lacks 'switched off (enabled=0)' "$T/log" "and nobody says it was switched off"

echo "--- Linux: Nutanix Guest Tools is named, not removed"
mkdir -p /usr/local/nutanix/ngt
lrun
has 'RESULT oldtools=manual|Nutanix Guest Tools||hcimig does not uninstall it' "$T/log" "named as work for a person"
[ -d /usr/local/nutanix/ngt ] && ok "nothing of it removed" || fail "its folder was removed"

echo
[ "$FAILS" = 0 ] && echo "ALL OK" || { echo "$FAILS FAILED"; exit 1; }
