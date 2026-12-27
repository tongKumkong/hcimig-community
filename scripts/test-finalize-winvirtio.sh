#!/bin/sh
# Test the Windows VirtIO part of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# (the block between "# BEGIN winvirtio" and "# END winvirtio") in a
# container:
#   scripts/test-finalize-winvirtio.sh
# A directory stands in for the mounted Windows volume, with small registry
# hives made on the spot, and another for the platform's tools image. What
# is checked is what ends up in the hives and on the "volume"; whether a
# real Windows then starts from a VirtIO disk is a matter for the lab.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --tmpfs /small:size=36m -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-winvirtio.sh --inside
fi
need="jq hivexget hivexregedit python3"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/winvirtio.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
fact() { :; }
eval "$(sed -n '/^ci() {/,/^}/p' "$FIN")"
eval "$(sed -n '/^win_os_line() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
label_like() { :; }
# What writes a registry file (hcimig hive) has its own test: test-finalize-winwrite.sh.
HCIMIG_BIN=$T/hcimig; printf '#!/bin/sh\ncase "$2" in settle) cp "$3" "$4"; echo clean ;; put) cat "$3" > "$4" ;; esac\n' > "$HCIMIG_BIN"; chmod +x "$HCIMIG_BIN"
eval "$(sed -n '/^# BEGIN winwrite/,/^# END winwrite/p' "$FIN")"
eval "$(sed -n '/^# BEGIN winvirtio/,/^# END winvirtio/p' "$FIN")"
eval "$(sed -n '/^# BEGIN guesttools/,/^# END guesttools/p' "$FIN")"
type tools_firstboot_linux >/dev/null 2>&1 && ok "the guesttools block loads on its own" || { fail "guesttools block not found"; exit 1; }
type win_virtio >/dev/null 2>&1 && ok "the winvirtio block loads on its own" || { fail "block not found"; exit 1; }

# An empty registry hive: header, one bin, a root key and its security cell.
cat > "$T/mkhive.py" <<'PY'
import struct, sys
hdr = bytearray(4096); hdr[0:4] = b'regf'
struct.pack_into('<II', hdr, 4, 1, 1)
struct.pack_into('<IIII', hdr, 20, 1, 3, 0, 1)
struct.pack_into('<III', hdr, 36, 0x20, 0x1000, 1)
c = 0
for i in range(0, 508, 4): c ^= struct.unpack_from('<I', hdr, i)[0]
struct.pack_into('<I', hdr, 508, c)
hb = bytearray(4096); hb[0:4] = b'hbin'; struct.pack_into('<II', hb, 4, 0, 0x1000)
name = b'ROOT'
nk = b'nk' + struct.pack('<HQIIIIIIIIII', 0x2c, 0, 0, 0, 0, 0, 0xffffffff, 0xffffffff, 0, 0xffffffff, 0, 0xffffffff)
nk += struct.pack('<IIIII', 0, 0, 0, 0, 0) + struct.pack('<HH', len(name), 0) + name
nksz = (4 + len(nk) + 7) & ~7
skoff = 0x20 + nksz
nk = bytearray(nk); struct.pack_into('<I', nk, 2 + 2 + 8 + 4 + 4 + 4 + 4 + 4 + 4 + 4 + 4, skoff)
sk = b'sk' + struct.pack('<HIIII', 0, skoff, skoff, 1, 0)
sksz = (4 + len(sk) + 7) & ~7
hb[0x20:0x20 + nksz] = struct.pack('<i', -nksz) + bytes(nk) + b'\0' * (nksz - 4 - len(nk))
hb[skoff:skoff + sksz] = struct.pack('<i', -sksz) + sk + b'\0' * (sksz - 4 - len(sk))
struct.pack_into('<i', hb, skoff + sksz, 0x1000 - skoff - sksz)
open(sys.argv[1], 'wb').write(bytes(hdr) + bytes(hb))
PY
mkhive() { # file prefix reg-lines...
  local f=$1 pfx=$2; shift 2
  python3 "$T/mkhive.py" "$f" || return 1
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'; printf '%b' "$@"; } > "$T/seed.reg"
  hivexregedit --merge --prefix "$pfx" "$f" "$T/seed.reg"
}
S='HKEY_LOCAL_MACHINE\\SYSTEM'; W='HKEY_LOCAL_MACHINE\\SOFTWARE'
python3 "$T/mkhive.py" "$T/probe.hive" && hivexsh "$T/probe.hive" <<<'ls' >/dev/null 2>&1 && ok "an empty hive can be made and read" || { fail "cannot make a registry hive in the test container"; exit 1; }

# The tools image: a driver per Windows version, as on HCI's image.
TOOLS=$T/tools
for v in Win10 Win8 Win7 Wlh Wnet; do for a in amd64 x86; do for d in viostor vioscsi netkvm balloon; do
  mkdir -p "$TOOLS/$d/$v/$a"; echo "$d $v $a sys" > "$TOOLS/$d/$v/$a/$d.sys"; echo inf > "$TOOLS/$d/$v/$a/$d.inf"; echo cat > "$TOOLS/$d/$v/$a/$d.cat"
done; done; done
# The driver of HCI's communication device has another file name than its folder.
for v in Win10 Win8 Win7 Wlh Wnet; do for a in amd64 x86; do
  mkdir -p "$TOOLS/vioserial/$v/$a"; echo "vioser $v $a sys" > "$TOOLS/vioserial/$v/$a/vioser.sys"; echo inf > "$TOOLS/vioserial/$v/$a/vioser.inf"
done; done
# ... and the installers, as on HCI's image.
mkdir -p "$TOOLS/bin" "$TOOLS/ModulesUpdate/mod" "$TOOLS/cert"
echo exe > "$TOOLS/VMOptimizationTools.exe"; echo dll > "$TOOLS/cl_ev.dll"; echo x > "$TOOLS/bin/sftoolservice.exe"; echo c > "$TOOLS/cert/root.cer"
echo '#!/bin/bash' > "$TOOLS/install.sh"; echo tgz > "$TOOLS/VMOptimizationToolsLinux.tar.gz"; echo deb > "$TOOLS/VMOptimizationTools.deb"
echo big > "$TOOLS/ModulesUpdate/mod/a.ko"; echo bb > "$TOOLS/busybox_x64"; echo readme > "$TOOLS/README-EN"

winroot() { # name system-seed software-seed [64]
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/Windows/System32/config" "$R/Windows/System32/drivers" "$R/Windows/System32/WindowsPowerShell/v1.0"
  : > "$R/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
  [ "${4:-}" = 64 ] && mkdir -p "$R/Windows/SysWOW64"
  mkhive "$R/Windows/System32/config/SYSTEM" 'HKEY_LOCAL_MACHINE\SYSTEM' "$2" || fail "$1: SYSTEM hive not made"
  mkhive "$R/Windows/System32/config/SOFTWARE" 'HKEY_LOCAL_MACHINE\SOFTWARE' "$3" || fail "$1: SOFTWARE hive not made"
  H=$R/Windows/System32/config/SYSTEM; SW=$R/Windows/System32/config/SOFTWARE
}
apply() { # runs what fix_windows does around win_virtio
  : > "$T/log"; REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_virtio "$R" "$H" ControlSet001 "$REG"
  tools_firstboot_windows "$R" ControlSet001
  NET_SCHEDULED=""   # the network part has its own test (test-finalize-winnet.sh)
  firstboot_windows "$R" ControlSet001 "$REG"
  if [ "$WIN_VIRTIO" != injected ] && [ -n "$FIRSTBOOT_PLACED${FIRSTBOOT_GONE:-}" ]; then
    hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/merge.err" || fail "the tools service lines do not merge: $(cat "$T/merge.err")"
  fi
  if [ "$WIN_VIRTIO" = injected ]; then
    hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/merge.err" || fail "the generated registry lines do not merge: $(cat "$T/merge.err")"
    win_device_path "$SW"; soft_write "$SW"
  fi
}
val() { hivexget "$1" "$2" "$3" 2>/dev/null | tr -d '\r'; }

# Seeds: K writes a key with every level above it, V a value line.
K() { local r=$1 k p; shift; k=$r; for p in "$@"; do k="$k\\\\$p"; printf '[%s]\\r\\n\\r\\n' "$k"; done; }
SEL="$(K "$S" Select)[$S\\\\Select]\r\n\"Current\"=dword:00000001\r\n\r\n"
SVC="$(K "$S" ControlSet001 Services storahci)[$S\\\\ControlSet001\\\\Services\\\\storahci]\r\n\"Start\"=dword:00000003\r\n\r\n"
SYS10="$SEL$SVC$(K "$S" DriverDatabase DriverInfFiles)"
NT() { printf '%s' "$(K "$W" Microsoft 'Windows NT' CurrentVersion)[$W\\\\Microsoft\\\\Windows NT\\\\CurrentVersion]\r\n\"CurrentVersion\"=\"$1\"\r\n${2:-}\r\n"; }
CV="$(K "$W" Microsoft Windows CurrentVersion)"
SW10="$(NT 6.3 '"CurrentMajorVersionNumber"=dword:0000000a\r\n')$CV[$W\\\\Microsoft\\\\Windows\\\\CurrentVersion]\r\n\"ProgramFilesDir\"=\"C:\\\\\\\\Program Files\"\r\n\r\n"

# 1. Windows Server 2016/2019/2022 (64-bit), no driver inside, tools image present.
winroot w10 "$SYS10" "$SW10" 64
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$WIN_VIRTIO" injected "Windows 10 family: driver injected"
is "$(cat "$R/Windows/System32/drivers/viostor.sys" 2>/dev/null)" "viostor Win10 amd64 sys" "the 64-bit Windows 10 driver file is in System32\\drivers"
is "$(val "$H" '\ControlSet001\Services\viostor' Start)" 0 "service viostor starts at boot"
is "$(val "$H" '\ControlSet001\Services\viostor' Type)" 1 "service type: kernel driver"
is "$(val "$H" '\ControlSet001\Services\viostor' Group)" "SCSI miniport" "load order group"
is "$(val "$H" '\ControlSet001\Services\viostor' ImagePath)" 'system32\drivers\viostor.sys' "image path"
is "$(val "$H" '\ControlSet001\Services\viostor\Parameters\PnpInterface' 5)" 1 "PCI interface declared"
is "$(val "$H" '\DriverDatabase\DriverInfFiles\viostor.inf' Active)" viostor.inf_hcimig "driver database: package registered"
is "$(val "$H" '\DriverDatabase\DriverPackages\viostor.inf_hcimig\Configurations\viostor_conf' Service)" viostor "driver database: configuration names the service"
is "$(val "$H" '\DriverDatabase\DriverPackages\viostor.inf_hcimig\Descriptors\PCI\VEN_1AF4&DEV_1001&SUBSYS_00021AF4&REV_00' Configuration)" viostor_conf "driver database: the VirtIO disk (legacy id) is matched"
is "$(val "$H" '\DriverDatabase\DriverPackages\viostor.inf_hcimig\Descriptors\PCI\VEN_1AF4&DEV_1042&SUBSYS_11001AF4&REV_01' Configuration)" viostor_conf "driver database: the VirtIO disk (modern id) is matched"
hivexsh "$H" <<<'cd \DriverDatabase\DeviceIds\PCI\VEN_1AF4&DEV_1001&SUBSYS_00021AF4&REV_00' >/dev/null 2>&1 && ok "driver database: device id listed" || fail "device id key missing"
hivexsh "$H" <<<'cd \ControlSet001\Control\CriticalDeviceDatabase' >/dev/null 2>&1 && fail "critical device database written on a Windows 10 system" || ok "no critical device database entries on Windows 8 and later"
for d in viostor vioscsi netkvm balloon; do [ -s "$R/Windows/Drivers/hcimig-virtio/$d/$d.inf" ] || fail "driver package $d not copied"; done; [ -s "$R/Windows/Drivers/hcimig-virtio/vioserial/vioser.inf" ] || fail "the driver of the communication device (vioserial) not copied"; ok "driver packages copied for Windows to install at first start"
case "$(val "$SW" '\Microsoft\Windows\CurrentVersion' DevicePath)" in '%SystemRoot%\inf;%SystemRoot%\Drivers\hcimig-virtio\viostor;'*netkvm*) ok "Windows is told where the driver packages are" ;; *) fail "DevicePath: $(val "$SW" '\Microsoft\Windows\CurrentVersion' DevicePath)" ;; esac
is "$(val "$SW" '\Microsoft\Windows\CurrentVersion' ProgramFilesDir)" 'C:\Program Files' "other values of the key are untouched"
is "$(val "$H" '\ControlSet001\Services\storahci' Start)" 3 "other services are untouched by this step"
grep -q "copied from the tools image" "$T/log" && ok "said in the log" || fail "nothing in the log"
# A second cutover of the same system does not stack entries.
HCIMIG_TOOLS_DIR=$TOOLS win_device_path "$SW"; soft_write "$SW"; n=$(val "$SW" '\Microsoft\Windows\CurrentVersion' DevicePath | grep -o 'hcimig-virtio\\viostor' | wc -l)
is "$n" 1 "running it again does not add the folders twice"

# 1b. The platform's tools are scheduled for the first start of this Windows.
is "$TOOLS_SCHEDULED" windows "Windows: tools scheduled for the first start"
D="$R/Windows/Temp/hcimig-vmtools"
[ -s "$D/VMOptimizationTools.exe" ] && [ -s "$D/bin/sftoolservice.exe" ] && [ -s "$D/cert/root.cer" ] && [ -s "$D/viostor/Win10/amd64/viostor.inf" ] && ok "the installer and what it needs are in the system" || fail "installer files missing in $D: $(ls "$D" 2>/dev/null | tr '\n' ' ')"
[ ! -e "$D/install.sh" ] && [ ! -e "$D/VMOptimizationTools.deb" ] && [ ! -e "$D/ModulesUpdate" ] && [ ! -e "$D/VMOptimizationToolsLinux.tar.gz" ] && ok "the Linux packages are not copied into a Windows" || fail "Linux packages were copied into Windows"
FBD="$R/Windows/Temp/hcimig-firstboot"
[ ! -e "$D/hcimig-run.cmd" ] && [ -s "$FBD/hcimig-run.cmd" ] && ok "the one-time script is in its own folder, not in the copy of the tools image" || fail "script place: $(ls "$D" "$FBD" 2>&1 | tr '\n' ' ')"
[ ! -e "$FBD/hcimig-net.cmd" ] && ! grep -q 'hcimig-net' "$FBD/hcimig-run.cmd" && ok "no network part when no network settings were asked for" || fail "network part without network settings"
grep -q 'VMOptimizationTools.exe /quiet >>' "$FBD/hcimig-run.cmd" && ! grep -q '/scmtinstall' "$FBD/hcimig-run.cmd" && grep -q 'sc delete hcimig-vmtools' "$FBD/hcimig-run.cmd" && ok "the script installs unattended and removes its own service" || fail "run script: $(cat "$FBD/hcimig-run.cmd" 2>/dev/null)"
[ "$(grep -c $'\r$' "$FBD/hcimig-run.cmd")" = "$(wc -l < "$FBD/hcimig-run.cmd")" ] && ok "the script has Windows line ends" || fail "the script has Unix line ends"
RUN=$(tr -d '\r' < "$FBD/hcimig-run.cmd")
lno() { printf '%s\n' "$RUN" | grep -n -F -- "$1" | head -1 | cut -d: -f1; }
[ "$(lno 'pnputil /add-driver "%VIOSER%" /install')" -lt "$(lno 'VMOptimizationTools.exe /quiet >>')" ] && [ "$(lno 'pnputil -i -a "%VIOSER%"')" -lt "$(lno 'VMOptimizationTools.exe /quiet >>')" ] && [ "$(lno 'set VIOSER=%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf')" -lt "$(lno 'pnputil /add-driver')" ] && ok "the driver of HCI's communication device is offered to Windows before the installer runs" || fail "no driver install before the installer"
[ "$(lno 'if "%WLH%"=="1" for %%d in (viostor vioscsi netkvm balloon)')" -lt "$(lno 'VMOptimizationTools.exe /quiet >>')" ] && [ "$(lno 'ver | find " 6.0."')" -lt "$(lno 'if "%WLH%"=="1" for')" ] && ok "Vista / Server 2008: Windows is given the drivers before the installer, which cannot add them there" || fail "no drivers before the installer for Vista / Server 2008"
[ "$(lno 'ping -n 61')" -lt "$(lno 'VMOptimizationTools.exe /quiet >>')" ] && ok "it waits until Windows has finished starting before the installer runs" || fail "no wait before the installer"
printf '%s\n' "$RUN" | grep -q 'if not exist "%RES%" goto installed' && printf '%s\n' "$RUN" | grep -q 'type "%RES%" >> "%LOG%"' && printf '%s\n' "$RUN" | grep -q 'if %TRY% GEQ 5 goto failed' && ok "the installer's failure file decides, its text goes to the log, and it is tried again" || fail "failure file not handled: $RUN"
[ "$(lno 'if exist hcimig-started.flag goto interrupted')" -lt "$(lno 'echo x> hcimig-started.flag')" ] && [ "$(lno 'echo x> hcimig-started.flag')" -lt "$(lno ':again')" ] && ok "an installer that Windows restarted under is never started again" || fail "no guard against a second run after a restart"
[ "$(lno 'ping -n 61')" -lt "$(lno 'set WAITRC=%ERRORLEVEL%')" ] && [ "$(lno 'if not "%WAITRC%"=="0" goto waitcut')" -lt "$(lno 'echo x> hcimig-started.flag')" ] && [ "$(printf '%s\n' "$RUN" | sed -n '/^:waitcut$/,/^:interrupted$/p' | grep -c -e '^exit /b 0$' -e 'goto remove' -e 'hcimig-started.flag')" = 1 ] && printf '%s\n' "$RUN" | sed -n '/^:waitcut$/,/^:interrupted$/p' | grep -q '^exit /b 0$' && ok "a wait that Windows cut short leaves no mark of a started installer and keeps the service for the next start" || fail "no guard for a wait that was cut short"
# "ver" says the word before the number in Windows' own language (Dutch: "[versie 5.1.2600]").
bad=""; n=0
while IFS= read -r p; do
  n=$((n+1))
  for w in Version version versie Versione; do
    hits=0; for v in 5.2.3790 6.0.6003 6.1.7601 10.0.20348; do [[ "Microsoft Windows [$w $v]" != *"$p"* ]] || hits=$((hits+1)); done
    [ "$hits" = 1 ] || bad="$bad; \"$p\" fits $hits of 4 versions as \"[$w ...]\""
  done
done < <(sed -n 's/.*ver | find "\([^"]*\)".*/\1/p' "$FIN" | sort -u)
[ "$n" = 3 ] && [ -z "$bad" ] && ok "the version of Windows is told by its number, whatever the language" || fail "$n text(s) looked for in the output of ver$bad"
printf '%s\n' "$RUN" | grep -q 'if %N% GTR 5 goto toomany' && ok "starts of Windows that end before the installer ran are repeated, at most five times" || fail "no limit on repeated starts"
[ "$(printf '%s\n' "$RUN" | tail -2 | head -1)" = 'reg delete "HKLM\SYSTEM\CurrentControlSet\Services\hcimig-vmtools" /f >nul 2>&1' ] && [ "$(printf '%s\n' "$RUN" | tail -1)" = 'rd /s /q "%FB%" >nul 2>&1' ] && [ "$(printf '%s\n' "$RUN" | grep -c '^goto remove$')" = 4 ] && ok "every ending removes the one-time service, also straight from the registry, and last the script's own folder" || fail "service removal: $(printf '%s\n' "$RUN" | tail -4)"
printf '%s\n' "$RUN" | sed -n '/^:remove$/,$p' | grep -q '^cd /d "%SystemRoot%\\Temp"$' && ok "the removal starts outside the folders it removes" || fail "no cd before the removal"
# After a good install the copy of the tools image goes; after a failure it stays.
INST=$(printf '%s\n' "$RUN" | sed -n '/^:installed$/,/^:failed$/p')
FAILP=$(printf '%s\n' "$RUN" | sed -n '/^:failed$/,/^:remove$/p')
printf '%s\n' "$INST" | grep -q '^rd /s /q "%SystemRoot%\\Temp\\hcimig-vmtools" >> "%LOG%" 2>&1$' && ok "after a good install the copy of the tools image is removed" || fail "no removal of the copy after a good install: $INST"
[ "$(printf '%s\n' "$INST" | grep -n 'goto keepcopy' | head -1 | cut -d: -f1)" -lt "$(printf '%s\n' "$INST" | grep -n '^rd /s /q' | cut -d: -f1)" ] && [ "$(printf '%s\n' "$INST" | grep -c 'CurrentVersion\\Run.* | find /i "hcimig-vmtools" >nul && goto keepcopy$')" = 4 ] && ok "it is kept when a Run entry of Windows (64- or 32-bit, Run or RunOnce) points into it" || fail "Run check: $INST"
! printf '%s\n' "$FAILP" | grep -q 'rd /s /q' && ok "after a failed install the copy stays for a run by hand" || fail "the copy is removed after a failure"
printf '%s\n' "$RUN" | grep -q "^for /f %%a in ('find /c \"x\" ^< hcimig-starts.txt') do set N=%%a\$" && ok "the count of starts is written the way cmd reads it" || fail "for /f line: $(printf '%s\n' "$RUN" | grep 'for /f')"
# The commands proven on the lab (2026-12-02), in their order. The pnputil
# form is chosen by the Windows version since 2026-12-05 (Windows 7 printed
# the new form's usage screen into the log).
PROVEN='cd /d "%SystemRoot%\Temp\hcimig-vmtools"
if exist hcimig-started.flag goto interrupted
echo x>> hcimig-starts.txt
ping -n 61 127.0.0.1 >nul
echo x> hcimig-started.flag
:again
set VIOSER=%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf
set PNPNEW=0
ver | find " 10." >nul && set PNPNEW=1
if exist "%VIOSER%" if "%PNPNEW%"=="1" pnputil /add-driver "%VIOSER%" /install >> "%LOG%" 2>&1
if exist "%VIOSER%" if "%PNPNEW%"=="0" pnputil -i -a "%VIOSER%" >> "%LOG%" 2>&1
VMOptimizationTools.exe /quiet >> "%LOG%" 2>&1
if not exist "%RES%" goto installed
if %TRY% GEQ 5 goto failed
ping -n 61 127.0.0.1 >nul
goto again
:installed
:failed
:interrupted
:toomany
:remove
sc config hcimig-vmtools start= disabled >> "%LOG%" 2>&1
sc delete hcimig-vmtools >> "%LOG%" 2>&1
reg delete "HKLM\SYSTEM\CurrentControlSet\Services\hcimig-vmtools" /f >nul 2>&1'
GOT=$(printf '%s\n' "$RUN" | grep -Fx -f <(printf '%s\n' "$PROVEN"))
[ "$GOT" = "$PROVEN" ] && ok "the commands proven on the lab are all there, once each, in their order" || fail "proven commands changed: $GOT"
is "$(val "$H" '\ControlSet001\Services\hcimig-vmtools' Start)" 2 "one-time service: starts by itself at boot"
is "$(val "$H" '\ControlSet001\Services\hcimig-vmtools' Type)" 16 "one-time service: own process"
is "$(val "$H" '\ControlSet001\Services\hcimig-vmtools' ObjectName)" LocalSystem "one-time service: the system account, no sign-in needed"
case "$(val "$H" '\ControlSet001\Services\hcimig-vmtools' ImagePath)" in '%SystemRoot%\System32\cmd.exe /c start "hcimig" /min %SystemRoot%\System32\cmd.exe /c %SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd') ok "one-time service: starts the script through cmd" ;; *) fail "ImagePath: $(val "$H" '\ControlSet001\Services\hcimig-vmtools' ImagePath)" ;; esac

# 1c. Windows: the install reports to the manager when the manager gave a
#     code. The script is not run here (no Windows): what is checked is
#     what is placed, and where the reports and the removal sit in it.
is "$(printf '%s\n' "$RUN" | grep -c '^set REP=rem$')" 1 "no code from the manager: the reports are comments (set REP=rem; it is only set to the reporter when its files are there)"
[ ! -e "$FBD/report.conf" ] && [ ! -e "$FBD/hcimig-report.ps1" ] && ok "no code from the manager: nothing of the reporter is placed" || fail "reporter placed without a code"
winroot wrep "$SYS10" "$SW10" 64
OPT=([tools_report_token]=0123456789abcdef0123456789abcdef01234567 [tools_report_job]=job-7 [tools_report_url]='https://192.0.2.10:8443 https://203.0.113.5:9443' \
  [tools_report_pin]='sha256//QUJD=' [tools_report_fp]='ab12 cd34'); HCIMIG_TOOLS_DIR=$TOOLS apply; OPT=()
FBD="$R/Windows/Temp/hcimig-firstboot"
[ "$TOOLS_REPORT" = 1 ] && [ "$(stat -c %a "$FBD/report.conf")" = 600 ] && grep -q '^fp=ab12 cd34$' "$FBD/report.conf" && grep -q '^token=0123456789abcdef' "$FBD/report.conf" && ok "Windows: the report settings are placed next to the first-start script (fingerprints for the certificate check)" || fail "report.conf: $(ls -l "$FBD" 2>&1 | tr '\n' ' ')"
[ -s "$FBD/hcimig-report.ps1" ] && [ "$(grep -c $'\r$' "$FBD/hcimig-report.ps1")" = "$(wc -l < "$FBD/hcimig-report.ps1")" ] && ok "Windows: the reporter is placed, with Windows line ends" || fail "hcimig-report.ps1 missing or Unix line ends"
PS1=$(tr -d '\r' < "$FBD/hcimig-report.ps1")
printf '%s\n' "$PS1" | grep -q 'SecurityProtocol = 3072' && printf '%s\n' "$PS1" | grep -q 'ServerCertificateValidationCallback' && printf '%s\n' "$PS1" | grep -q 'Timeout = 10000' && ! printf '%s\n' "$PS1" | grep -qE 'Invoke-RestMethod|ConvertTo-Json|\[ordered\]|-Tail ' && ok "Windows: the reporter forces TLS 1.2, checks the certificate's fingerprint, ends every send after 10 s, and uses nothing newer than PowerShell 2.0" || fail "reporter content"
OWN=$(printf '%s\n' "$PS1" | grep -n 'hcimig-report.exe' | head -1 | cut -d: -f1); NET=$(printf '%s\n' "$PS1" | grep -n 'HttpWebRequest' | head -1 | cut -d: -f1)
[ -n "$OWN" ] && [ "$OWN" -lt "$NET" ] && printf '%s\n' "$PS1" | grep -q 'if ((0, 3) -contains \$st) { Remove-Item \$mark; exit 0 }' && printf '%s\n' "$PS1" | grep -A3 '(0, 3, 4) -contains \$st' | grep -q '^      continue$' && ok "Windows: hcimig's own program is asked first, and its word is final (not sent: only the program again, after the wait)" || fail "Windows: the own program is not asked first"
RUN=$(tr -d '\r' < "$FBD/hcimig-run.cmd")
lno() { printf '%s\n' "$RUN" | grep -n -F -- "$1" | head -1 | cut -d: -f1; }
[ "$(lno 'icacls "%FB%\report.conf" /inheritance:r /grant:r *S-1-5-18:F *S-1-5-32-544:F')" -lt "$(lno '%REP% start')" ] && printf '%s\n' "$RUN" | grep -q 'S-1-5-32-544:F >nul 2>&1 || del /f /q "%FB%\\report.conf"' && ok "Windows: the code is made readable by SYSTEM and Administrators only (by SID) before any report, and removed where that fails" || fail "ACL line: $RUN"
for e in 'start 0 na na %N%' 'try %TRY%' 'failed %TRY% %RC% vendor-result-file' 'ok %TRY% %RC% na' 'gave-up %TRY% %RC% vendor-result-file' 'gave-up 0 na restarted-during-install' 'gave-up 0 na windows-ended-before-install'; do
  printf '%s\n' "$RUN" | grep -qF "%REP% $e <nul >> \"%LOG%\" 2>&1" || fail "no report: $e"
done; ok "Windows: reports at the start, each try, each failure, and every ending"
[ "$(lno 'VMOptimizationTools.exe /quiet >>')" = "$(( $(lno 'set RC=%ERRORLEVEL%') - 1 ))" ] && ok "Windows: the installer's own status is taken right after it ends, apart from the wrapper's" || fail "status not taken right after the installer"
for s in ':installed' ':failed' ':interrupted' ':toomany'; do
  sec=$(printf '%s\n' "$RUN" | sed -n "/^$s\$/,/^goto remove\$\|^:remove\$/p")
  printf '%s\n' "$sec" | grep -q '^%REP% ' || fail "$s: no report before the removal"
done; ok "Windows: every ending reports before the one-time folder (and with it the code) is removed"
[ "$(printf '%s\n' "$RUN" | tail -1)" = 'rd /s /q "%FB%" >nul 2>&1' ] && ok "Windows: the code goes with the folder at every ending" || fail "last line"
# A last report that reached nobody: asked for again as the last thing
# before the removal, and a start of Windows in between goes back to it.
LATE='"%FB%\hcimig-report.exe" later "%FB%" %REP% <nul >> "%LOG%" 2>&1'
[ "$(lno ':remove')" -lt "$(lno ':late')" ] && [ "$(lno ':late')" -lt "$(lno "$LATE")" ] && [ "$(lno "$LATE")" -lt "$(lno 'sc config hcimig-vmtools start= disabled')" ] && ok "Windows: a last report that reached nobody is said again before anything is removed" || fail "no later report, or out of place: $RUN"
[ "$(lno 'hcimig-report.ps1" set REP=')" -lt "$(lno 'if exist "%FB%\hcimig-late.flag" goto late')" ] && [ "$(lno 'if exist "%FB%\hcimig-late.flag" goto late')" -lt "$(lno '%REP% start')" ] && ok "Windows: a start in between goes on with that report, the installer does not run again" || fail "no way back to the later report"
printf '%s\n' "$RUN" | grep -F "$LATE" | grep -q '^if not "%OWN%"=="failed" if exist "%FB%\\hcimig-late.flag" if exist "%FB%\\report.conf" ' && ok "Windows: not from a folder others may write to, and not without the report settings" || fail "the later report is not guarded"
GOT=$(printf '%s\n' "$RUN" | grep -Fx -f <(printf '%s\n' "$PROVEN"))
[ "$GOT" = "$PROVEN" ] && ok "Windows: with reports, the commands proven on the lab are still all there, in their order" || fail "proven commands changed: $GOT"
# Which ports it has open again: in the background, first of all, with a log of
# its own, and once more before the removal; a restart then comes back to that.
printf '%s\n' "$RUN" | grep -q '" look "' && fail "Windows: the open ports are said although the manager did not ask" || ok "Windows: nothing is said of the open ports where the manager did not ask"
winroot wlook "$SYS10" "$SW10" 64; PROGS_WAS=$TOOLS_REPORT_PROGS; TOOLS_REPORT_PROGS=$T/wprogs; mkdir -p "$TOOLS_REPORT_PROGS"; echo exe > "$TOOLS_REPORT_PROGS/windows-amd64"
OPT=([tools_report_token]=0123456789abcdef0123456789abcdef01234567 [tools_report_job]=job-7 [tools_report_url]='https://192.0.2.10:8443' [tools_report_look]=1 [ran_auto]='Payroll;My Sync Agent' [ran_by_hand]='Tomcat9;MSSQL$X;A & B %PATH%'); HCIMIG_TOOLS_DIR=$TOOLS apply; OPT=(); TOOLS_REPORT_PROGS=$PROGS_WAS
is "$TOOLS_OWN $(tr '\n' '|' < "$R/Windows/Temp/hcimig-firstboot/look.services")" '1 auto Payroll|auto My Sync Agent|hand Tomcat9|hand MSSQL$X|hand A & B %PATH%|' "Windows: the services that ran on the old machine are told to the program that stays"
RUN=$(tr -d '\r' < "$R/Windows/Temp/hcimig-firstboot/hcimig-run.cmd")
LOOK='if not "%OWN%"=="failed" if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.exe"'
LOOKS='"%FB%\hcimig-report.exe" look "%FB%" "%SystemRoot%\Temp\hcimig-ports.log" <nul >nul 2>&1'
[ "$TOOLS_LOOK" = 1 ] && [ "$(lno 'if exist "%FB%\hcimig-late.flag" goto late')" -lt "$(lno "$LOOK start \"\" /b $LOOKS")" ] && [ "$(lno "$LOOK start \"\" /b $LOOKS")" -lt "$(lno '%REP% start')" ] && ok "Windows: asked for, the open ports are said beside the install" || fail "Windows: look: $TOOLS_LOOK $RUN"
[ "$(lno "$LATE")" -lt "$(lno "$LOOK echo late > \"%FB%\hcimig-late.flag\"")" ] && [ "$(lno "$LOOK echo late > \"%FB%\hcimig-late.flag\"")" -lt "$(lno "$LOOK $LOOKS")" ] && [ "$(lno "$LOOK $LOOKS")" -lt "$(lno 'sc config hcimig-vmtools start= disabled')" ] && ok "Windows: and again before the removal; a restart in between comes back to it" || fail "Windows: look at the end: $RUN"
grep -q '\[ "\$FIRSTBOOT_PLACED" != 1 \] || look_result' "$FIN" && ok "fix_windows says so once the registry was changed" || fail "RESULT look line not written by fix_windows"
if command -v pwsh >/dev/null 2>&1; then
  pwsh -NoProfile -Command '$e=$null; [void][System.Management.Automation.Language.Parser]::ParseFile($args[0], [ref]$null, [ref]$e); if ($e.Count) { $e | % { $_.Message }; exit 1 }' "$FBD/hcimig-report.ps1" && ok "Windows: the reporter parses (pwsh)" || fail "the reporter does not parse"
fi

# 2. Windows Server 2008 R2 (6.1, 64-bit): Win7 driver, critical device database.
SYS61="$SEL$(K "$S" ControlSet001 Control CriticalDeviceDatabase)"
SW61="$(NT 6.1)$CV[$W\\\\Microsoft\\\\Windows\\\\CurrentVersion]\r\n\"DevicePath\"=\"C:\\\\\\\\old\"\r\n\r\n"
winroot w61 "$SYS61" "$SW61" 64
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$(cat "$R/Windows/System32/drivers/viostor.sys" 2>/dev/null)" "viostor Win7 amd64 sys" "Windows 7 / 2008 R2: its own driver version"
is "$(val "$H" '\ControlSet001\Control\CriticalDeviceDatabase\pci#ven_1af4&dev_1001&subsys_00021af4&rev_00' Service)" viostor "critical device database names the service"
hivexsh "$H" <<<'cd \DriverDatabase' >/dev/null 2>&1 && fail "driver database written on an old Windows" || ok "no driver database on an old Windows"
case "$(val "$SW" '\Microsoft\Windows\CurrentVersion' DevicePath)" in 'C:\old;%SystemRoot%\Drivers\hcimig-virtio\viostor;'*) ok "an existing DevicePath is kept and extended" ;; *) fail "DevicePath: $(val "$SW" '\Microsoft\Windows\CurrentVersion' DevicePath)" ;; esac

# 3. 32-bit Windows 8.1 (6.3 without the Windows 10 number).
SW63="$(NT 6.3)$CV"
winroot w63 "$SYS10" "$SW63"
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$(cat "$R/Windows/System32/drivers/viostor.sys" 2>/dev/null)" "viostor Win8 x86 sys" "32-bit Windows 8.1: the x86 Windows 8 driver"

# 4. The tools were installed before the migration: nothing is copied.
SYSP="$SYS10$(K "$S" ControlSet001 Services viostor)[$S\\\\ControlSet001\\\\Services\\\\viostor]\r\n\"Start\"=dword:00000000\r\n\r\n"
winroot wp "$SYSP" "$SW10" 64; echo "vendor driver" > "$R/Windows/System32/drivers/VIOSTOR.SYS"
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$WIN_VIRTIO" present "driver already in the system: recognised"
is "$(cat "$R/Windows/System32/drivers/VIOSTOR.SYS")" "vendor driver" "the installed driver file is not replaced"
[ ! -d "$R/Windows/Drivers/hcimig-virtio" ] && ok "nothing copied next to it" || fail "driver packages copied although the driver was installed"

# 5. No driver inside and no tools image: stays on IDE, with the reason.
winroot wn "$SYS10" "$SW10" 64
HCIMIG_TOOLS_DIR=$T/none apply
is "$WIN_VIRTIO" "" "no tools image: not claimed"
case "$WIN_VIRTIO_WHY" in *"no tools image"*) ok "the reason says what to do" ;; *) fail "reason: $WIN_VIRTIO_WHY" ;; esac
[ ! -e "$R/Windows/System32/drivers/viostor.sys" ] && ok "nothing written" || fail "a driver appeared from nowhere"

# 5b. Windows Server 2003 (5.2, build 3790, 32-bit), as run on the lab: the
# disk driver of that version is put in, the tools install is NOT
# scheduled (the installer needs restarts and a person there), and the
# record says so.
SW52="$(NT 5.2 '"CurrentBuildNumber"="3790"\r\n')$CV"
winroot w52 "$SYS61" "$SW52"
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$WIN_VIRTIO" injected "Windows Server 2003: the disk driver is injected"
is "$(cat "$R/Windows/System32/drivers/viostor.sys" 2>/dev/null)" "viostor Wnet x86 sys" "Windows Server 2003: the driver of that version (Wnet, x86)"
is "$TOOLS_SCHEDULED" "" "Windows Server 2003: the tools install is not scheduled"
[ -e "$R/Windows/Temp/hcimig-vmtools" ] && fail "Windows Server 2003: the installer was copied in anyway" || ok "Windows Server 2003: no installer copied into the system"
[ -e "$R/Windows/Temp/hcimig-firstboot" ] && fail "Windows Server 2003: a first-start script was placed for the tools" || ok "Windows Server 2003: no first-start service for the tools"
grep -q "older than Windows Vista / Server 2008" "$T/log" && ok "Windows Server 2003: the record says why and what to do" || fail "Windows Server 2003: no reason in the record: $(cat "$T/log")"

# 6. A Windows version the tools image has no driver for.
SWXP="$(NT 5.1)$CV"
winroot wxp "$SYS61" "$SWXP"
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$WIN_VIRTIO" "" "no driver for this Windows in the image: not claimed"
case "$WIN_VIRTIO_WHY" in *"no VirtIO disk driver for this Windows"*) ok "the reason names the version problem" ;; *) fail "reason: $WIN_VIRTIO_WHY" ;; esac

# 7. Tools switched off in Settings: nothing is copied or scheduled (the
#    disk driver is still injected: that is not optional for VirtIO).
winroot woff "$SYS10" "$SW10" 64
OPT=([guest_tools]=0); HCIMIG_TOOLS_DIR=$TOOLS apply; OPT=()
is "$TOOLS_SCHEDULED" "" "tools switched off: not scheduled"
is "$WIN_VIRTIO" injected "tools switched off: the disk driver is still injected"
[ ! -e "$R/Windows/Temp/hcimig-vmtools" ] && ok "tools switched off: nothing copied" || fail "installer copied although switched off"
hivexsh "$H" <<<'cd \ControlSet001\Services\hcimig-vmtools' >/dev/null 2>&1 && fail "service created although switched off" || ok "tools switched off: no service"
#    The same on disks where an earlier run, or an earlier migration, had placed it.
winroot woff2 "$SYS10" "$SW10" 64
HCIMIG_TOOLS_DIR=$TOOLS apply
is "$FIRSTBOOT_PLACED,$(val "$H" '\ControlSet001\Services\hcimig-vmtools' Start)" 1,2 "the tools are placed"
OPT=([guest_tools]=0); HCIMIG_TOOLS_DIR=$TOOLS apply; OPT=()
hivexsh "$H" <<<'cd \ControlSet001\Services\hcimig-vmtools' >/dev/null 2>&1 && fail "switched off after that: the service of the earlier run stays and installs them" || ok "switched off after that: the service of the earlier run is gone"
hivexsh "$H" <<<'cd \ControlSet001\Services\viostor' >/dev/null 2>&1 && ok "and nothing else is" || fail "the disk driver's service is gone too"

# 8. Linux: installer copied, one-time unit enabled.
lroot() { L=$T/$1; rm -rf "$L"; mkdir -p "$L/etc/systemd/system" "$L/usr/lib/systemd" "$L/var/lib" "$L/usr/bin" "$L/lib/modules/5.14.0-1/kernel/drivers/char"; : > "$L/usr/lib/systemd/systemd"; : > "$L/lib/modules/5.14.0-1/modules.dep"; : > "$L/lib/modules/5.14.0-1/kernel/drivers/char/virtio_console.ko.xz"; }
lroot lin; : > "$L/usr/bin/dpkg"
: > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
is "$TOOLS_SCHEDULED" linux "Linux: tools scheduled for the first start"
[ -s "$L/var/lib/hcimig-tools/install.sh" ] && [ -s "$L/var/lib/hcimig-tools/VMOptimizationToolsLinux.tar.gz" ] && [ -s "$L/var/lib/hcimig-tools/VMOptimizationTools.deb" ] && ok "Linux: installer and packages copied (the .deb too: this system has dpkg)" || fail "Linux installer files missing: $(ls "$L/var/lib/hcimig-tools" 2>/dev/null | tr '\n' ' ')"
[ ! -e "$L/var/lib/hcimig-tools/VMOptimizationTools.exe" ] && ok "Linux: no Windows files copied" || fail "Windows installer copied into Linux"
[ -L "$L/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service" ] && [ "$(readlink "$L/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service")" = ../hcimig-vmtools.service ] && ok "Linux: one-time unit enabled" || fail "unit not enabled"
grep -q 'ExecStart=/bin/sh /var/lib/hcimig-tools/run-once.sh' "$L/etc/systemd/system/hcimig-vmtools.service" && grep -q 'Type=simple' "$L/etc/systemd/system/hcimig-vmtools.service" && ok "Linux: the unit runs the script once" || fail "unit content"
grep -q 'install.sh -scmtinstall </dev/null' "$L/var/lib/hcimig-tools/run-once.sh" && ok "Linux: the installer runs unattended, with no terminal to ask" || fail "run-once.sh does not run the installer unattended"
grep -q 'TimeoutStartSec=infinity' "$L/etc/systemd/system/hcimig-vmtools.service" && ! grep -q 'Type=oneshot' "$L/etc/systemd/system/hcimig-vmtools.service" && ok "Linux: no time limit on the installer, and the start of the system does not wait for it" || fail "the unit has a time limit or holds up the start"
[ "$(grep -n '^finish "$rc"\|install.sh -scmtinstall' "$L/var/lib/hcimig-tools/run-once.sh" | head -1 | grep -c scmtinstall)" = 1 ] && [ "$(grep -c 'systemctl disable' "$L/var/lib/hcimig-tools/run-once.sh")" = 1 ] && sed -n '/^finish() {/,/^}/p' "$L/var/lib/hcimig-tools/run-once.sh" | grep -q 'systemctl disable' && ok "Linux: the unit is removed only after the installer (a reload of systemd in between must not change how it runs)" || fail "the unit is removed before the installer ends"
[ -x "$L/var/lib/hcimig-tools/run-once.sh" ] && sh -n "$L/var/lib/hcimig-tools/run-once.sh" && ok "Linux: the script is executable and parses" || fail "run-once.sh not runnable"
# run it for real against a stand-in installer: it removes itself after success
RUNR=$T/runroot; rm -rf "$RUNR"; mkdir -p "$RUNR/var/lib/hcimig-tools" "$RUNR/var/log" "$RUNR/etc/systemd/system/multi-user.target.wants"
sed "s#/var/lib/hcimig-tools#$RUNR/var/lib/hcimig-tools#g; s#/var/log/#$RUNR/var/log/#g; s#/etc/systemd/system#$RUNR/etc/systemd/system#g; s#^ *systemctl #true #" "$L/var/lib/hcimig-tools/run-once.sh" > "$RUNR/run.sh"
printf '#!/bin/bash\necho "args: $*"; [ -e %s ] && echo "UNIT-STILL-THERE"; read -r x && echo "ASKED" ; exit 0\n' "$RUNR/etc/systemd/system/hcimig-vmtools.service" > "$RUNR/var/lib/hcimig-tools/install.sh"; : > "$RUNR/etc/systemd/system/hcimig-vmtools.service"
sh "$RUNR/run.sh"
grep -q UNIT-STILL-THERE "$RUNR/var/log/hcimig-vmtools.log" && ok "Linux: run for real, the unit's file is still there while the installer runs" || fail "the unit was gone while the installer ran"
grep -q 'args: -scmtinstall' "$RUNR/var/log/hcimig-vmtools.log" && ! grep -q ASKED "$RUNR/var/log/hcimig-vmtools.log" && grep -q 'status 0' "$RUNR/var/log/hcimig-vmtools.log" && ok "Linux: run for real, the installer gets its switch, cannot ask, and the result is logged" || fail "run log: $(cat "$RUNR/var/log/hcimig-vmtools.log" 2>/dev/null)"
[ ! -e "$RUNR/var/lib/hcimig-tools" ] && [ ! -e "$RUNR/etc/systemd/system/hcimig-vmtools.service" ] && ok "Linux: after a good install the copies and the unit are gone" || fail "leftovers after a good install"
# a failing installer: tried again at the next two starts, then left for a run by hand
# The tools came along with the copy: the platform is told; a fresh install
# has told it already.
grep -q "already installed, skip" "$L/var/lib/hcimig-tools/run-once.sh" && ok "Linux: tools that came along are announced to the platform" || fail "copied tools are not announced"
(
  cp "$L/var/lib/hcimig-tools/run-once.sh" "$T/skip.sh"; mkdir -p "$T/sk/bin" "$T/sk/tools/x64" "$T/sk/d"
  printf '#!/bin/sh\necho "$@" >> %s/told\n' "$T/sk" > "$T/sk/tools/x64/vtp-sangfor-vmstools-install"; chmod +x "$T/sk/tools/x64/vtp-sangfor-vmstools-install"
  printf '#!/bin/sh\necho x86_64\n' > "$T/sk/bin/uname"; chmod +x "$T/sk/bin/uname"
  for c in 'find vmtools already installed, skip install' 'finished installation'; do
    mkdir -p "$T/sk/d"; printf '#!/bin/bash\nexit 0\n' > "$T/sk/d/install.sh"; echo "$c" > "$T/sk/vendor.log"; rm -f "$T/sk/told"
    sed -e "s#/var/log/sangfor_vmtools_install.log#$T/sk/vendor.log#; s#/usr/local/VMOptimizationTools/#$T/sk/tools/#; s#^D=.*#D=$T/sk/d#; s#^U=.*#U=$T/sk/unit#; s#^LOG=.*#LOG=$T/sk/log#" "$T/skip.sh" > "$T/sk/run.sh"
    PATH="$T/sk/bin:$PATH" sh "$T/sk/run.sh"; cat "$T/sk/told" 2>/dev/null || echo none
  done
) > "$T/sk.out" 2>&1
is "$(tr '\n' ' ' < "$T/sk.out")" "InstallSuccess none " "Linux: told once for copied tools, not after a fresh install"
mkdir -p "$RUNR/var/lib/hcimig-tools"; printf '#!/bin/bash\nexit 3\n' > "$RUNR/var/lib/hcimig-tools/install.sh"; : > "$RUNR/etc/systemd/system/hcimig-vmtools.service"; : > "$RUNR/var/log/hcimig-vmtools.log"
sh "$RUNR/run.sh"
[ -e "$RUNR/etc/systemd/system/hcimig-vmtools.service" ] && grep -q 'status 3' "$RUNR/var/log/hcimig-vmtools.log" && grep -q 'tried again at the next start' "$RUNR/var/log/hcimig-vmtools.log" && ok "Linux: a failed install keeps the unit, to try again at the next start" || fail "failed install: no second try"
sh "$RUNR/run.sh"; [ -e "$RUNR/etc/systemd/system/hcimig-vmtools.service" ] && ok "Linux: second failure, still one try left" || fail "gave up after two tries"
sh "$RUNR/run.sh"
[ ! -e "$RUNR/etc/systemd/system/hcimig-vmtools.service" ] && [ -e "$RUNR/var/lib/hcimig-tools/install.sh" ] && [ "$(grep -c 'status 3' "$RUNR/var/log/hcimig-vmtools.log")" = 3 ] && ok "Linux: after three failed tries the unit is gone and the installer stays for a run by hand" || fail "after three failures: $(cat "$RUNR/var/log/hcimig-vmtools.log")"

# 8c. Linux: the install reports to the manager (a stand-in curl on PATH
#     records each request). The install itself must not change: not when
#     the manager answers, not when curl fails, hangs, or is not there.
TOK=0123456789abcdef0123456789abcdef01234567
ROPT() { OPT=([tools_report_token]=$TOK [tools_report_job]=job-7 [tools_report_url]='https://192.0.2.10:8443 https://203.0.113.5:9443' \
  [tools_report_pin]='sha256//QUJD=;sha256//REVG=' [tools_report_fp]='ab12 cd34' [tools_report_limit]=2 [tools_report_retry]="${RETRY_OPT:- }"); }
FAKE=$T/fakebin; mkdir -p "$FAKE"
cat > "$FAKE/curl" <<'CURL'
#!/bin/sh
for a in "$@"; do case "$a" in --help) [ "${FAKE_MODE:-ok}" = oldtls ] || echo "     --pinnedpubkey <hashes> Public key to verify peer against"; exit 0 ;; esac; done
o=$FAKE_OUT/req.$$; printf '%s\n' "$@" > "$o.args"; prev=""
for a in "$@"; do case "$prev" in --data-binary) cp "${a#@}" "$o.json" ;; -K) cp "$a" "$o.cfg" ;; esac; prev=$a; done
case "${FAKE_MODE:-ok}" in hang) exec sleep 300 ;; fail) exit 7 ;; oldtls|oldtls-pin) printf 000; exit 35 ;; esac
printf 200
CURL
# A wget stand-in: notes that it was called, keeps the body and its settings file.
cat > "$FAKE/wget" <<'WGET'
#!/bin/sh
o=$FAKE_OUT/wget.$$; printf '%s\n' "$@" > "$o.args"; [ -n "$WGETRC" ] && cp "$WGETRC" "$o.cfg"
for a in "$@"; do case "$a" in --post-file=*) cp "${a#--post-file=}" "$o.json" ;; esac; done
exit 0
WGET
chmod 755 "$FAKE/wget"
chmod 755 "$FAKE/curl"
lroot linr; ROPT; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=()
LD=$L/var/lib/hcimig-tools
[ "$TOOLS_REPORT" = 1 ] && [ "$(stat -c %a "$LD/report.conf")" = 600 ] && [ "$(stat -c %a "$LD/report.sh")" = 700 ] && ok "Linux: the report settings are placed, readable by root only (0600), the reporter 0700" || fail "report files: $TOOLS_REPORT $(ls -l "$LD" 2>&1 | tr '\n' ' ')"
grep -qx "token=$TOK" "$LD/report.conf" && grep -qx 'job=job-7' "$LD/report.conf" && grep -qx 'url=https://192.0.2.10:8443 https://203.0.113.5:9443' "$LD/report.conf" && grep -qx 'pin=sha256//QUJD=;sha256//REVG=' "$LD/report.conf" && ok "Linux: the settings hold the job, the code, both addresses and the key pins" || fail "report.conf: $(cat "$LD/report.conf")"
sh -n "$LD/report.sh" && ok "Linux: the reporter parses as plain sh" || fail "report.sh does not parse"
lroot linr2; OPT=([tools_report_token]='abc;rm -rf /' [tools_report_job]=j [tools_report_url]=https://192.0.2.10:8443); : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=()
[ "$TOOLS_SCHEDULED" = linux ] && [ ! -e "$L/var/lib/hcimig-tools/report.conf" ] && grep -q 'do not look as expected' "$T/log" && ok "Linux: settings that do not look as expected are not written; the install is still scheduled" || fail "bad settings: $(cat "$T/log")"
lroot linr3; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && [ ! -e "$L/var/lib/hcimig-tools/report.conf" ] && [ ! -e "$L/var/lib/hcimig-tools/report.sh" ] && ok "Linux: no code from the manager, no reporter" || fail "reporter placed without a code"
# One start of the system with a stand-in installer, paths moved under $RR.
RR=$T/rr
rsetup() {
  rm -rf "$RR"; mkdir -p "$RR/var/lib/hcimig-tools" "$RR/var/log" "$RR/etc/systemd/system" "$RR/out"
  cp -p "$LD/report.conf" "$RR/var/lib/hcimig-tools/"
  sed "s#/var/lib/hcimig-tools#$RR/var/lib/hcimig-tools#g; s#/var/log/#$RR/var/log/#g" "$LD/report.sh" > "$RR/var/lib/hcimig-tools/report.sh"
  sed "s#/var/lib/hcimig-tools#$RR/var/lib/hcimig-tools#g; s#/var/log/#$RR/var/log/#g; s#/etc/systemd/system#$RR/etc/systemd/system#g; s#^ *systemctl #true #" "$LD/run-once.sh" > "$RR/run.sh"
  : > "$RR/etc/systemd/system/hcimig-vmtools.service"
}
rinst() { printf '#!/bin/bash\ndate +%%s > %s/out/inst-start\necho "unpacking VMOptimizationToolsLinux.tar.gz"\necho "dracut: FAILED to build /boot/initramfs-x.img"\nexit %s\n' "$RR" "$1" > "$RR/var/lib/hcimig-tools/install.sh"; }
rrun() { local t0; t0=$(date +%s); FAKE_OUT=$RR/out FAKE_MODE=$1 PATH="$FAKE:$PATH" sh "$RR/run.sh"; RUN_S=$(( $(date +%s) - t0 )); INST_AFTER=$(( $(cat "$RR/out/inst-start" 2>/dev/null || echo 9999) - t0 )); sleep 1; }
evs() { for f in "$RR"/out/req.*.json; do [ -f "$f" ] && python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["event"], d["try"], d["exit"])' "$f"; done | sort; }
jget() { for f in "$RR"/out/req.*.json; do python3 -c 'import json,sys
d=json.load(open(sys.argv[1]))
if d["event"]==sys.argv[2]: print(eval(sys.argv[3]))' "$f" "$1" "$2"; done 2>/dev/null | head -1; }
# a: the manager answers; a good install.
rsetup; rinst 0; rrun ok
is "$(evs | tr '\n' ',')" "ok 1 0,start 1 None," "Linux: a good install reports its start and its end"
is "$(jget ok 'd["job"],d["seconds"]>=0,d["tls"],d["tool"],d["wrapper"]')" "('job-7', True, 'pinned', 'curl', 'done')" "Linux: the end report names the job, the time taken, the key check and the tool"
is "$(jget start 'd["env"]["system"],bool(d["env"]["kernel"]),bool(d["env"]["arch"]),d["env"]["init"] in ("systemd","openrc","upstart","sysvinit","other"),d["env"]["firmware"] in ("uefi","bios")')" "('linux', True, True, True, True)" "Linux: the reports carry what the system is (kernel, architecture, init system, firmware)"
is "$(jget ok 'all(k in d["env"] for k in ("os_id","os_version","os_name","packages","selinux","apparmor","root_bus","initramfs"))')" True "Linux: the record has distribution, packages, SELinux/AppArmor, root disk bus and initramfs tool"
# The addresses of the cards, for the hand-off record: "mac=address/prefix;"
# pairs, or empty where this system has no ip command; never anything else.
is "$(jget ok '__import__("re").fullmatch(r"(([0-9a-f]{2}:){5}[0-9a-f]{2}=[0-9a-fA-F.:]+/[0-9]+;)*", d["env"]["addrs"]) is not None')" True "Linux: the report carries the cards' addresses as mac=address/prefix pairs (or none)"
a=$(cat "$RR"/out/req.*.args); c=$(cat "$RR"/out/req.*.cfg 2>/dev/null)
case "$a" in *"$TOK"*) fail "the code is on curl's command line" ;; *) ok "Linux: the code is not on the command line" ;; esac
case "$c" in *"Authorization: HcimigTools $TOK"*) ok "Linux: the code goes in an Authorization header from a file" ;; *) fail "no Authorization header: $c" ;; esac
printf '%s\n' "$a" | grep -qx -- '--pinnedpubkey' && printf '%s\n' "$a" | grep -qx 'sha256//QUJD=;sha256//REVG=' && printf '%s\n' "$a" | grep -qx 'https://192.0.2.10:8443/api/tools-report' && ok "Linux: sent to the first address, the manager's key pinned" || fail "curl args: $a"
[ "$(ls "$RR"/out/req.*.args | wc -l)" = 2 ] && ok "Linux: one request per report when the first address answers" || fail "requests: $(ls "$RR/out")"
[ ! -e "$RR/var/lib/hcimig-tools" ] && grep -q "report 'ok': sent to https://192.0.2.10:8443" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: after the last report the code goes with the copies; the local log says what was sent" || fail "after a good install: $(ls -la "$RR/var/lib/hcimig-tools" 2>&1) $(cat "$RR/var/log/hcimig-vmtools.log")"
# b: a failing installer: three starts; the reports say which try, the
#    installer's status, the stage its own words name, the end of its output.
rsetup; rinst 3; rrun ok; rrun ok; rrun ok
is "$(evs | tr '\n' ',')" "failed 1 3,failed 2 3,gave-up 3 3,start 1 None,try 2 None,try 3 None," "Linux: a failing install reports each try and gives up after the third"
is "$(jget gave-up 'd["stage"],d["wrapper"],"FAILED to build" in d["text"],"unpacking" in d["text"]')" "('initramfs', 'left-for-a-run-by-hand', True, True)" "Linux: the failure names its stage (the last line its own words point to) and carries the installer's output"
[ ! -e "$RR/var/lib/hcimig-tools/report.conf" ] && [ ! -e "$RR/var/lib/hcimig-tools/report.sh" ] && [ -e "$RR/var/lib/hcimig-tools/install.sh" ] && ok "Linux: after giving up the code is removed, the installer stays for a run by hand" || fail "after giving up: $(ls -a "$RR/var/lib/hcimig-tools")"
# c: curl hangs: the installer starts at once, and every report ends after
#    its limit (2 s here); the install comes out the same.
rsetup; rinst 0; rrun hang
[ "$INST_AFTER" -le 1 ] && ok "Linux: with a manager that hangs, the installer still starts at once (${INST_AFTER} s)" || fail "the installer waited ${INST_AFTER} s for a report"
[ "$RUN_S" -le 14 ] && [ ! -e "$RR/var/lib/hcimig-tools" ] && grep -q 'status 0' "$RR/var/log/hcimig-vmtools.log" && grep -q "report 'ok': not sent to" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: a hanging send is ended after its limit (whole run ${RUN_S} s); the install is the same; the log says it was not sent" || fail "hang: ${RUN_S} s, $(cat "$RR/var/log/hcimig-vmtools.log")"
sleep 3; for p in /proc/[0-9]*; do tr '\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep -q '^sleep 300 ' && fail "a hanging curl was left running" || ok "Linux: nothing of a hanging send is left running"
# d: curl fails (no route): the same install, tried at both addresses once.
rsetup; rinst 0; rrun fail
[ ! -e "$RR/var/lib/hcimig-tools" ] && [ "$(grep -c "report 'ok': not sent to" "$RR/var/log/hcimig-vmtools.log")" = 2 ] && ok "Linux: a failing send is tried at the two addresses once each; the install is the same" || fail "fail: $(cat "$RR/var/log/hcimig-vmtools.log")"
[ -z "$(ls "$RR"/out/wget.* 2>/dev/null)" ] && ok "Linux: a manager that is not reached is not tried again with wget" || fail "wget was used after a plain failure"
# d1: with retries set (the default is "10 30"), a report that reached
#     nobody is sent again after each wait; one that was sent is not.
SAVEL=$L; lroot linr4; OPT=([tools_report_token]=$TOK [tools_report_job]=job-7 [tools_report_url]=https://192.0.2.10:8443); : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=(); L4=$L; L=$SAVEL
grep -qx 'retry=10 30' "$L4/var/lib/hcimig-tools/report.conf" && ok "Linux: by default a report that reached nobody is tried again after 10 s and 30 s" || fail "default retry: $(cat "$L4/var/lib/hcimig-tools/report.conf")"
sed -i 's/^retry=.*/retry=0 0/' "$LD/report.conf"
rsetup; rinst 0; rrun fail
[ "$(grep -c "report 'ok': not sent to" "$RR/var/log/hcimig-vmtools.log")" = 6 ] && [ "$(grep -c "report 'ok': nobody reached; trying again" "$RR/var/log/hcimig-vmtools.log")" = 2 ] && ok "Linux: a report that reached nobody is tried again at each wait (both addresses each time)" || fail "retry: $(cat "$RR/var/log/hcimig-vmtools.log")"
rsetup; rinst 0; rrun ok
[ "$(ls "$RR"/out/req.*.args | wc -l)" = 2 ] && ! grep -q "trying again" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: a report that was sent is not sent again" || fail "sent twice: $(ls "$RR/out")"
sed -i 's/^retry=.*/retry= /' "$LD/report.conf"
# d2: a curl too old for TLS 1.2 and for the key check (Red Hat / CentOS 6;
#     seen on the lab: every report ended with curl status 35): wget sends it.
rsetup; rinst 0; rrun oldtls
[ "$(ls "$RR"/out/wget.*.json 2>/dev/null | wc -l)" = 2 ] && ok "Linux: an old curl that cannot agree on TLS: both reports go out with wget" || fail "old curl: wget calls: $(ls "$RR/out")"
is "$(for f in "$RR"/out/wget.*.json; do python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["event"], d["tool"], d["tls"])' "$f"; done | sort | tr '\n' ',')" "ok wget unchecked,start wget unchecked," "Linux: the report sent with wget says so (tool wget, key not checked)"
case "$(cat "$RR"/out/wget.*.args)" in *"$TOK"*) fail "the code is on wget's command line" ;; *) ok "Linux: with wget the code is not on the command line either" ;; esac
grep -q "Authorization: HcimigTools $TOK" "$RR"/out/wget.*.cfg && ok "Linux: with wget the code goes in a header from a file" || fail "wget: no header file"
grep -q "trying wget" "$RR/var/log/hcimig-vmtools.log" && grep -q "report 'ok': sent to https://192.0.2.10:8443 (wget" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: the local log says curl could not and wget sent it" || fail "old curl log: $(cat "$RR/var/log/hcimig-vmtools.log")"
# d3: a curl that can check the key and still gets no TLS: wget, which
#     checks nothing, is not used in its place.
rsetup; rinst 0; rrun oldtls-pin
[ -z "$(ls "$RR"/out/wget.* 2>/dev/null)" ] && ok "Linux: a curl that checks the manager's key is never replaced by wget" || fail "wget was used although curl checks the key"
# e: no curl and no wget in the system: a PATH that holds every command of
#    this machine except those two.
NOCURL=$T/nocurl; mkdir -p "$NOCURL"; SH=$(command -v sh)
for d in $(printf '%s' "$PATH" | tr ':' ' '); do
  for f in "$d"/*; do b=${f##*/}; case $b in curl|wget) continue ;; esac; [ -e "$NOCURL/$b" ] || ln -s "$f" "$NOCURL/$b" 2>/dev/null; done
done
rsetup; rinst 0; FAKE_OUT=$RR/out PATH="$NOCURL" "$SH" "$RR/run.sh"; sleep 1
[ ! -e "$RR/var/lib/hcimig-tools" ] && grep -q 'neither curl nor wget' "$RR/var/log/hcimig-vmtools.log" && grep -q 'status 0' "$RR/var/log/hcimig-vmtools.log" && [ -s "$RR/out/inst-start" ] && ok "Linux: without curl or wget nothing is sent, the log says so, the install is the same" || fail "no tool: $(cat "$RR/var/log/hcimig-vmtools.log")"

# f: hcimig's own program beside the reporter: it sends; curl is not asked.
#    When it says "not sent" that is final; only when it cannot run here
#    does the system's curl send.
own() { printf '#!/bin/sh\necho "$@" >> %s/out/own.args\ngrep -q "\\"tool\\":\\"hcimig\\"" "$2" && grep -q "\\"tls\\":\\"pinned\\"" "$2" && echo body-ok >> %s/out/own.args\n%s\n' "$RR" "$RR" "$1" > "$RR/var/lib/hcimig-tools/hcimig-report"; chmod 700 "$RR/var/lib/hcimig-tools/hcimig-report"; }
rsetup; rinst 0; own 'echo "sent to https://192.0.2.10:8443 (HTTP 200)"; exit 0'; rrun ok
[ "$(grep -c body-ok "$RR/out/own.args")" = 2 ] && [ -z "$(ls "$RR"/out/req.* 2>/dev/null)" ] && grep -q "report 'ok': sent to https://192.0.2.10:8443 (HTTP 200)" "$RR/var/log/hcimig-vmtools.log" && [ ! -e "$RR/var/lib/hcimig-tools" ] && ok "Linux: hcimig's own program sends both reports, curl is not used, the program goes with the copies" || fail "own program: $(ls "$RR/out"; cat "$RR/var/log/hcimig-vmtools.log")"
grep -q "$TOK" "$RR/out/own.args" && fail "the code is on the program's command line" || ok "Linux: the code is not on the program's command line"
rsetup; rinst 0; own 'echo "not sent to https://192.0.2.10:8443: this is not the certificate of the manager"; exit 4'; rrun ok
[ -z "$(ls "$RR"/out/req.* 2>/dev/null)" ] && grep -q "not the certificate" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: what the program did not send is not sent in another way" || fail "curl was used after the program's no"
rsetup; rinst 0; own 'exit 126'; rrun ok
[ "$(ls "$RR"/out/req.*.args | wc -l)" = 2 ] && grep -q "cannot run here (status 126)" "$RR/var/log/hcimig-vmtools.log" && ok "Linux: where the program cannot run, curl sends" || fail "no fallback: $(cat "$RR/var/log/hcimig-vmtools.log")"
rsetup; rinst 3; own 'exit 4'; rrun ok; rrun ok; rrun ok
[ ! -e "$RR/var/lib/hcimig-tools/hcimig-report" ] && [ -e "$RR/var/lib/hcimig-tools/install.sh" ] && ok "Linux: after giving up the program is removed too" || fail "the program stayed"
# g: a last report that reached nobody (a new VM started without its
#    network): "hcimig-report later" is asked before anything is removed. A
#    restart in between comes back to it and does not install again.
late() { # WHAT the stand-in does first when it is asked for later
  cat > "$RR/var/lib/hcimig-tools/hcimig-report" <<LATE
#!/bin/sh
if [ "\$1" != later ]; then
  [ -n "\$HCIMIG_REP_LATE" ] || { echo "not sent to https://192.0.2.10:8443: no route to host"; exit 4; }
  cat "\$2" >> $RR/out/late.json; echo "sent to https://192.0.2.10:8443 (HTTP 200)"; exit 0
fi
echo "\$@" >> $RR/out/late.args; ls $RR/etc/systemd/system >> $RR/out/late.args
$1
shift 2; IFS='
'
HCIMIG_REP_LATE=1 "\$@" \$(cat $RR/var/lib/hcimig-tools/later-ok)
LATE
  chmod 700 "$RR/var/lib/hcimig-tools/hcimig-report"
}
rsetup; rinst 0; late 'kill -9 $PPID; exit 1'; rrun ok 2>/dev/null
RD=$RR/var/lib/hcimig-tools
[ "$(sed -n '1p;2p;3p;6p' "$RD/later-ok" | tr '\n' ' ')" = "ok 1 0 done " ] && [ "$(cat "$RD/ended")" = 0 ] && [ -s "$RD/report.conf" ] && [ -e "$RR/etc/systemd/system/hcimig-vmtools.service" ] && ok "Linux: the last report is kept for later with its words; the unit and the files stay for it" || fail "later: $(ls -la "$RD"; cat "$RD/later-ok")"
grep -qx "later $RD sh $RD/report.sh" "$RR/out/late.args" && ok "Linux: hcimig's own program is told the folder and the reporter" || fail "later: $(cat "$RR/out/late.args")"
late :; rrun ok
[ "$(grep -c 'installer ended' "$RR/var/log/hcimig-vmtools.log")" = 1 ] && [ ! -e "$RD" ] && [ ! -e "$RR/etc/systemd/system/hcimig-vmtools.service" ] && ok "Linux: after a restart the report is said, the installer does not run again, and everything is removed" || fail "after a restart: $(ls -la "$RD" 2>&1; cat "$RR/var/log/hcimig-vmtools.log")"
is "$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["event"], d["try"], d["exit"], d["wrapper"])' "$RR/out/late.json")" "ok 1 0 done" "Linux: the later report is the one that was lost"
# h: the addresses are announced at every start of the script, beside the
#    install, and the script ends only after that: systemd would end it.
rsetup; rinst 0; own "[ \"\$1\" != announce ] || { sleep 3; ls -d $RR/var/lib/hcimig-tools >> $RR/out/own.args 2>&1; echo announced >> $RR/out/own.args; exit 0; }"; rrun ok
[ "$(head -1 "$RR/out/own.args")" = announce ] && [ "$(grep -cx announced "$RR/out/own.args")" = 1 ] && [ "$INST_AFTER" -lt 3 ] && [ ! -e "$RD" ] && ! grep -qx "$RD" "$RR/out/own.args" && ok "Linux: the addresses are announced beside the install, the copies do not wait for it, the script does" || fail "announce: $INST_AFTER s, $(cat "$RR/out/own.args")"
rsetup; echo 0 > "$RD/ended"; own ''; rrun ok
[ "$(cat "$RR/out/own.args")" = announce ] && [ ! -e "$RR/out/inst-start" ] && [ ! -e "$RD" ] && ok "Linux: a start that only has the last report left announces them too" || fail "announce after a restart: $(cat "$RR/out/own.args")"
rsetup; rinst 0; late :; sed -i 's/^  \[ -n .*exit 4; }$//' "$RD/hcimig-report"; rrun ok
[ ! -e "$RR/out/late.args" ] && [ ! -e "$RD" ] && ok "Linux: a report that arrived is not kept" || fail "later was asked for a report that arrived"
# h: which ports the system has open again (tools_report_look): said beside the
#    install and once more at its end; that call waits, and the installer's copies
#    are gone by then. Not without the manager's word, and not without the program.
peek() { printf '#!/bin/sh\n[ "$1" = look ] || { echo "sent to https://192.0.2.10:8443 (HTTP 200)"; exit 0; }\necho "$@" $(ls %s) >> %s/out/look.args\n' "$RD" "$RR" > "$RD/hcimig-report"; chmod 700 "$RD/hcimig-report"; }
rsetup; rinst 0; peek; rrun ok
[ ! -e "$RR/out/look.args" ] && ok "Linux: nothing is said of the open ports where the manager did not ask" || fail "look without the manager's word"
rsetup; rinst 0; peek; echo look=1 >> "$RD/report.conf"; : > "$RD/VMOptimizationToolsLinux.tar.gz"; rrun ok
[ "$(grep -c "^look $RD $RR/var/log/hcimig-vmtools.log " "$RR/out/look.args")" = 2 ] && head -n 1 "$RR/out/look.args" | grep -q 'Linux.tar.gz' && ! tail -n 1 "$RR/out/look.args" | grep -q 'Linux.tar.gz\|install.sh' && ok "Linux: the open ports are said beside the install and at its end, when the installer's copies are gone" || fail "look: $(cat "$RR/out/look.args")"
[ ! -e "$RD" ] && [ ! -e "$RR/etc/systemd/system/hcimig-vmtools.service" ] && ok "Linux: after that everything is removed as before" || fail "after look: $(ls -la "$RD" 2>&1)"
rsetup; rinst 3; peek; echo look=1 >> "$RD/report.conf"; rrun ok
[ "$(wc -l < "$RR/out/look.args")" = 2 ] && [ -e "$RD/install.sh" ] && [ -s "$RD/report.conf" ] && ok "Linux: a failed try waits for it too, and keeps what the next start needs" || fail "look after a failed try: $(cat "$RR/out/look.args"; ls -a "$RD")"
rrun ok; rrun ok
[ -e "$RD/install.sh" ] && [ -z "$(ls "$RD" | grep 'look\|report')" ] && ok "Linux: after giving up nothing of it stays" || fail "after giving up: $(ls -a "$RD")"
TOOLS_REPORT_PROGS=$T/look-progs; mkdir -p "$TOOLS_REPORT_PROGS"; for p in linux-386 linux-amd64 windows-386 windows-amd64 windows60-386 windows60-amd64; do echo $p > "$TOOLS_REPORT_PROGS/$p"; done
SAVEL=$L; lroot linlook; ROPT; OPT[tools_report_look]=1; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ ! -e "$L/var/lib/hcimig-tools/look.services" ] && ! grep -q 'services' "$T/log" && ok "Linux: nothing is said of services where none was named" || fail "services without a name: $(cat "$T/log")"
OWN_PLACED=""; lroot linown; ROPT; OPT[tools_report_look]=1; OPT[ran_auto]=ledger.service; OPT[ran_by_hand]='till.service;wg-quick@shop.service'; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; own_left
is "$(tr '\n' '|' < "$L/var/lib/hcimig-tools/look.services")$(grep -c 'RESULT services=placed' "$T/log"),$(grep -c WARN "$T/log")" 'auto ledger.service|hand till.service|hand wg-quick@shop.service|1,0' "Linux: the same, and the RESULT line says so"
PROGS_WAS=$TOOLS_REPORT_PROGS; TOOLS_REPORT_PROGS=$T/none; OWN_PLACED=""; lroot linown2; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; own_left; TOOLS_REPORT_PROGS=$PROGS_WAS
[ ! -e "$L/var/lib/hcimig-tools/look.services" ] && ! grep -q 'RESULT services' "$T/log" && grep -q 'cannot start them on this system: till.service, wg-quick@shop.service. Start them on the new VM' "$T/log" && ok "Linux: where the program cannot be placed, a person is told which to start" || fail "services without the program: $(cat "$T/log")"
lroot linlook; ROPT; OPT[tools_report_look]=1; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
grep -qx look=1 "$L/var/lib/hcimig-tools/report.conf" && grep -q 'RESULT look=placed' "$T/log" && ok "Linux: asked for by the manager, the settings and the RESULT line say so" || fail "look=1: $(cat "$L/var/lib/hcimig-tools/report.conf" "$T/log")"
TOOLS_REPORT_PROGS=$T/none; lroot linlook2; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=(); L=$SAVEL
grep -q 'RESULT tools=scheduled' "$T/log" && ! grep -q 'look=placed' "$T/log" && ok "Linux: an image without the program does not promise it" || fail "look without the program: $(cat "$T/log")"
# Without the tools (switched off, no image of them, a kernel that cannot run them):
# the system says once that it is up, tells its routers its addresses, and all goes.
TOOLS_REPORT_PROGS=$T/look-progs
SAVED=$LD; LU=$T/linup/var/lib/hcimig-tools; UU=$T/linup/etc/systemd/system/hcimig-vmtools.service
for c in off none serial; do
  lroot linup; ROPT; OPT[tools_report_look]=1; : > "$T/log"; d=$TOOLS
  case $c in off) OPT[guest_tools]=0 ;; none) d=$T/none ;; serial) rm -rf "$L/lib/modules/5.14.0-1/kernel" ;; esac
  HCIMIG_TOOLS_DIR=$d tools_firstboot_linux "$L"; OPT=()
  [ -z "$TOOLS_SCHEDULED" ] && [ -x "$LU/run-once.sh" ] && [ ! -e "$LU/install.sh" ] && [ -s "$LU/report.conf" ] && [ -x "$LU/hcimig-report" ] && grep -q '^Description=First start' "$UU" && [ -L "$T/linup/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service" ] &&
    ! grep -q 'RESULT tools=\|will be installed' "$T/log" && grep -q 'RESULT look=placed' "$T/log" && ok "Linux without the tools ($c): the first-start script is placed alone, and no install is promised" || fail "without tools, $c: $(ls -la "$LU" 2>&1; cat "$T/log")"
done
LD=$LU; rsetup; printf '#!/bin/sh\necho "$1" >> %s/out/calls\n[ "$1" != announce ] || { sleep 2; echo told >> %s/out/calls; }\n' "$RR" "$RR" > "$RD/hcimig-report"; chmod 700 "$RD/hcimig-report"; mkdir -p "$RR/out"; rrun ok; LD=$SAVED
is "$(grep -c '^look$' "$RR/out/calls"),$(tail -n 1 "$RR/out/calls")" "2,told" "Linux without the tools: the open ports are looked at, and the script waits until the routers are told"
[ ! -e "$RD" ] && [ ! -e "$RR/etc/systemd/system/hcimig-vmtools.service" ] && ! grep -q 'installing' "$RR/var/log/hcimig-vmtools.log" && ok "Linux without the tools: after that nothing of it stays" || fail "without tools, afterwards: $(ls -la "$RD" 2>&1; cat "$RR/var/log/hcimig-vmtools.log")"
LD=$LU; rsetup; rm -f "$RD/hcimig-report"; rrun ok; LD=$SAVED
is "$(evs | tr '\n' ',')" "up 1 None," "Linux without the tools: one word that the system is up"
lroot linup; OPT=([guest_tools]=0); : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=()
[ ! -e "$LU" ] && [ ! -e "$UU" ] && ok "Linux: no tools and no code from the manager: nothing is placed" || fail "placed without a code: $(ls "$LU")"
lroot linup; rm -rf "$L/usr/lib/systemd" "$L/etc/systemd"; mkdir -p "$L/etc/rc.d/init.d"; printf '#!/bin/sh\ntouch /var/lock/subsys/local\n' > "$L/etc/rc.d/rc.local"; chmod 755 "$L/etc/rc.d/rc.local"; ROPT; OPT[guest_tools]=0; : > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=()
[ -x "$LU/run-once.sh" ] && [ "$(grep -c hcimig-vmtools "$L/etc/rc.d/rc.local")" = 2 ] && [ -z "$TOOLS_SCHEDULED" ] && grep -q 'by /etc/rc.d/rc.local' "$T/log" && ok "Linux without systemd and without the tools: started from its rc.local" || fail "rc.local: $(cat "$L/etc/rc.d/rc.local" "$T/log")"
L=$SAVEL
# The machine was moved by hcimig before, or this step runs again on the same disks: what stands there for a first start is not this one's.
again() { # NAME: a system with all of it
  lroot "$1"; mkdir -p "$LG" "$L/etc/systemd/system/multi-user.target.wants"; echo 3 > "$LG/attempts"; echo 0 > "$LG/ended"; echo token=OLD > "$LG/report.conf"
  for f in "$LG/run-once.sh" "$LG/install.sh" "$UG"; do echo old > "$f"; done; ln -s ../hcimig-vmtools.service "$L/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service"; : > "$T/log"
}
SAVEL=$L; LG=$T/again/var/lib/hcimig-tools; UG=$T/again/etc/systemd/system/hcimig-vmtools.service
again again; ROPT; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && [ ! -e "$LG/attempts" ] && [ ! -e "$LG/ended" ] && ! grep -q OLD "$LG/report.conf" && ! grep -qx old "$LG/install.sh" && ok "Linux moved a second time: its installer begins with the first try" || fail "moved a second time: $(ls "$LG" | tr '\n' ' ')"
grep -q 'an earlier migration' "$T/log" && ok "and the record says what was taken out" || fail "nothing about what was taken out: $(cat "$T/log")"
again again; OPT[guest_tools]=0; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ -x "$LG/run-once.sh" ] && [ ! -e "$LG/install.sh" ] && [ ! -e "$LG/attempts" ] && ok "the same with the tools switched off: the installer that came along does not run" || fail "moved a second time, tools off: $(ls "$LG" | tr '\n' ' ')"
again again; OPT=([guest_tools]=0); HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ ! -e "$LG" ] && [ ! -e "$UG" ] && [ ! -L "$L/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service" ] && ok "the same where nothing is placed: the earlier one does not start again" || fail "moved a second time, nothing placed: $(ls "$LG" "$UG" 2>&1 | tr '\n' ' ')"
lroot again; rm -rf "$L/usr/lib/systemd" "$L/etc/systemd"; mkdir -p "$L/etc/rc.d/init.d"; RC=$L/etc/rc.d/rc.local; printf '#!/bin/sh\n# f\374r den Start\ntouch /var/lock/subsys/local\nexit 0\n' > "$RC"; chmod 755 "$RC"; cp "$RC" "$T/rc.was"
ROPT; for f in 1 2 3; do HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L" > /dev/null; done
is "$(grep -ac '^\[ -x /var/lib/hcimig-tools/run-once.sh \]' "$RC"),$(grep -ac hcimig-vmtools "$RC")" 1,2 "without systemd: three runs on the same disks leave one start in rc.local"
OPT=([guest_tools]=0); HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=()
cmp -s "$RC" "$T/rc.was" && [ -x "$RC" ] && ok "and where nothing is placed rc.local is again what it was" || fail "rc.local: $(cat -v "$RC")"
L=$SAVEL
# Which build is placed: by the system's own loader / SysWOW64.
TOOLS_REPORT_PROGS=$T/progs; mkdir -p "$TOOLS_REPORT_PROGS"; for p in linux-386 linux-amd64 windows-386 windows-amd64; do echo $p > "$TOOLS_REPORT_PROGS/$p"; done
placed() { local root=$T/pr; rm -rf "$root"; mkdir -p "$root/d" "$root/lib64" "$root/Windows"; [ -z "$2" ] || mkdir -p "$(dirname "$root/$2")"; [ -z "$2" ] || ln -sf /nowhere "$root/$2"; tools_report_prog "$root/d" "$1"; cat "$root"/d/* 2>/dev/null; }
is "$(placed linux lib64/ld-linux-x86-64.so.2) $(placed linux lib/ld-linux.so.2)" "linux-amd64 linux-386" "the Linux program fits the system (64-bit, 32-bit)"
is "$(placed windows Windows/SysWOW64) $(placed windows '')" "windows-amd64 windows-386" "the Windows program fits the system (64-bit, 32-bit)"
TOOLS_REPORT_PROGS=$T/none; is "$(placed linux lib64/ld-linux-x86-64.so.2)" "" "an image without the program: none is placed"

# 9. Linux: already installed, no systemd, no dpkg, no image, switched off.
lroot lin2; mkdir -p "$L/etc/systemd/system/multi-user.target.wants"; : > "$L/etc/systemd/system/multi-user.target.wants/SangforVMSTool.service"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; is "$TOOLS_SCHEDULED" linux "Linux: tools already installed: the step is placed, to tell the platform"; rm -f "$L/usr/local/VMOptimizationTools"
lroot lin3; rm -f "$L/usr/lib/systemd/systemd"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; is "$TOOLS_SCHEDULED" "" "Linux without systemd: not scheduled (and said so)"
[ ! -e "$L/var/lib/hcimig-tools" ] && ok "Linux without systemd: nothing copied" || fail "copied although it cannot be run"
lroot lin4
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; [ "$TOOLS_SCHEDULED" = linux ] && [ ! -e "$L/var/lib/hcimig-tools/VMOptimizationTools.deb" ] && ok "Linux without dpkg: scheduled, the .deb is left out" || fail "no-dpkg case"
lroot lin5
HCIMIG_TOOLS_DIR=$T/none tools_firstboot_linux "$L"; is "$TOOLS_SCHEDULED" "" "Linux, no tools image: not scheduled"
lroot lin6
OPT=([guest_tools]=0); HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; OPT=(); is "$TOOLS_SCHEDULED" "" "Linux, switched off: not scheduled"

# 9b. Linux without systemd: the first-start run goes into the system's
#     rc.local (Red Hat 6 style, Debian style with a closing "exit 0", SUSE
#     style, none yet), and the run removes its lines again.
oldroot() { L=$T/$1; rm -rf "$L"; mkdir -p "$L/var/lib" "$L/usr/bin" "$L/etc/init.d" "$L/lib/modules/2.6.32-504.el6/kernel/drivers/char"; : > "$L/lib/modules/2.6.32-504.el6/modules.dep"; : > "$L/lib/modules/2.6.32-504.el6/kernel/drivers/char/virtio_console.ko"; }
MARK='hcimig-vmtools'
oldroot rh6; mkdir -p "$L/etc/rc.d/init.d"; printf '#!/bin/sh\ntouch /var/lock/subsys/local\n' > "$L/etc/rc.d/rc.local"; chmod 755 "$L/etc/rc.d/rc.local"; ln -s rc.d/rc.local "$L/etc/rc.local"
: > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
is "$TOOLS_SCHEDULED" linux "Red Hat 6 style: tools scheduled"
[ "$(grep -c "$MARK" "$L/etc/rc.d/rc.local")" = 2 ] && grep -q 'touch /var/lock/subsys/local' "$L/etc/rc.d/rc.local" && [ -L "$L/etc/rc.local" ] && [ -x "$L/etc/rc.d/rc.local" ] && ok "Red Hat 6 style: two marked lines in /etc/rc.d/rc.local, its own line and the link kept" || { fail "rc.local wrong"; cat "$L/etc/rc.d/rc.local"; }
[ -f "$L/var/lib/hcimig-tools/install.sh" ] && [ ! -e "$L/etc/systemd/system/hcimig-vmtools.service" ] && grep -q 'from /etc/rc.d/rc.local' "$T/log" && ok "Red Hat 6 style: installer copied, no systemd unit, the log names the file" || fail "copies or log wrong: $(cat "$T/log")"
sh -n "$L/etc/rc.d/rc.local" && ok "Red Hat 6 style: rc.local is still a valid script" || fail "rc.local does not parse"
oldroot deb; : > "$L/etc/debian_version"; printf '#!/bin/sh -e\n# By default this script does nothing.\n/usr/local/bin/own-thing\nexit 0\n' > "$L/etc/rc.local"; chmod 755 "$L/etc/rc.local"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && [ "$(tail -1 "$L/etc/rc.local")" = "exit 0" ] && [ "$(grep -n "$MARK" "$L/etc/rc.local" | head -1 | cut -d: -f1)" = 4 ] && grep -q own-thing "$L/etc/rc.local" && sh -n "$L/etc/rc.local" && ok "Debian style: the lines go in before the closing exit 0" || { fail "Debian rc.local wrong"; cat "$L/etc/rc.local"; }
oldroot suse; : > "$L/etc/SuSE-release"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && [ -x "$L/etc/init.d/after.local" ] && [ "$(head -1 "$L/etc/init.d/after.local")" = '#!/bin/sh' ] && [ "$(grep -c "$MARK" "$L/etc/init.d/after.local")" = 2 ] && ok "SUSE style: /etc/init.d/after.local is made, runnable" || fail "after.local wrong"
oldroot suse2; : > "$L/etc/SuSE-release"; printf '#!/bin/sh\n' > "$L/etc/rc.local"; chmod 755 "$L/etc/rc.local"; printf '#!/bin/sh\necho mine\n' > "$L/etc/init.d/after.local"; chmod 644 "$L/etc/init.d/after.local"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && ! grep -q "$MARK" "$L/etc/rc.local" && [ "$(grep -c "$MARK" "$L/etc/init.d/after.local")" = 2 ] && grep -q 'echo mine' "$L/etc/init.d/after.local" && ok "SUSE with an rc.local nobody runs: the lines go into after.local, whatever its mode" || fail "SUSE: the lines are not where they run"
oldroot rhnew; mkdir -p "$L/etc/rc.d/init.d"
HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ "$TOOLS_SCHEDULED" = linux ] && [ -x "$L/etc/rc.d/rc.local" ] && ok "Red Hat style without an rc.local: one is made" || fail "rc.local not made"
oldroot off; : > "$L/etc/debian_version"; printf '#!/bin/sh\nexit 0\n' > "$L/etc/rc.local"; chmod 644 "$L/etc/rc.local"
: > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"
[ -z "$TOOLS_SCHEDULED" ] && ! grep -q "$MARK" "$L/etc/rc.local" && [ ! -x "$L/etc/rc.local" ] && [ ! -e "$L/var/lib/hcimig-tools" ] && grep -q 'not set to run' "$T/log" && ok "an rc.local that is switched off is left alone, and the log says to install by hand" || fail "switched-off rc.local was touched: $(cat "$T/log")"
# A system whose disk these copies would fill, and one whose rc.local cannot
# be written: nothing is left in them, and the record says what is missing.
roomfor() { # MB of the package: of the 36 MB in /var/lib 32 stay free
  mkdir -p "$T/tools2/viostor"; cp "$TOOLS/install.sh" "$T/tools2/"; head -c "$1"M /dev/zero > "$T/tools2/VMOptimizationToolsLinux.tar.gz"
  oldroot room; mkdir -p /small/lib; rmdir "$L/var/lib"; ln -s /small/lib "$L/var/lib"; : > "$L/etc/debian_version"; : > "$T/log"
  HCIMIG_TOOLS_DIR=$T/tools2 tools_firstboot_linux "$L"
}
roomfor 8; [ -z "$TOOLS_SCHEDULED" ] && [ -z "$(ls -A /small/lib)" ] && [ ! -e "$L/etc/rc.local" ] && grep -q "WARN: guest tools: not installed by hcimig: their installer does not fit into /var/lib of this system (36 MB free)" "$T/log" && ok "a system without room for the installer: nothing is copied, and the record says so" || fail "no room: $(ls -A /small/lib; cat "$T/log")"
roomfor 1; [ "$TOOLS_SCHEDULED" = linux ] && [ -s /small/lib/hcimig-tools/install.sh ] && ok "  with a smaller package it is placed" || fail "small package: $(cat "$T/log")"
oldroot full; : > "$L/etc/debian_version"; printf '#!/bin/sh\nexit 0\n' > "$L/etc/rc.local"; chmod 755 "$L/etc/rc.local"; : > "$T/log"
( free_bytes() { echo 0; }; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L"; echo "scheduled=$TOOLS_SCHEDULED" >> "$T/log" )
grep -qx "scheduled=" "$T/log" && [ "$(cat "$L/etc/rc.local")" = "$(printf '#!/bin/sh\nexit 0')" ] && [ ! -e "$L/var/lib/hcimig-tools" ] && grep -q "WARN: guest tools: not installed by hcimig: /etc/rc.local, which would start" "$T/log" && ok "an rc.local that cannot be written keeps its text, and no copies are left" || fail "rc.local not written: $(cat "$T/log")"
# The run itself, on the Red Hat 6 style root: the installer is called, the
# lines go, everything else in rc.local stays, the link stays a link.
L=$T/rh6; RUNR=$T/runroot2; rm -rf "$RUNR"; mkdir -p "$RUNR/var/lib/hcimig-tools" "$RUNR/var/log" "$RUNR/etc/rc.d" "$RUNR/etc/init.d"
cp "$L/etc/rc.d/rc.local" "$RUNR/etc/rc.d/rc.local"; ln -s rc.d/rc.local "$RUNR/etc/rc.local"
sed "s#/var/lib/hcimig-tools#$RUNR/var/lib/hcimig-tools#g; s#/var/log/#$RUNR/var/log/#g; s#/etc/systemd/system#$RUNR/etc/systemd/system#g; s#/etc/rc.d/rc.local#$RUNR/etc/rc.d/rc.local#g; s# /etc/rc.local# $RUNR/etc/rc.local#g; s#/etc/init.d/after.local#$RUNR/etc/init.d/after.local#g; s#^ *systemctl #true #" "$L/var/lib/hcimig-tools/run-once.sh" > "$RUNR/run-once.sh"
printf '#!/bin/bash\necho "args: $*"; exit 0\n' > "$RUNR/var/lib/hcimig-tools/install.sh"
sh "$RUNR/run-once.sh"
grep -q 'args: -scmtinstall' "$RUNR/var/log/hcimig-vmtools.log" && ! grep -q "$MARK" "$RUNR/etc/rc.d/rc.local" && grep -q 'touch /var/lock/subsys/local' "$RUNR/etc/rc.d/rc.local" && [ -L "$RUNR/etc/rc.local" ] && [ ! -e "$RUNR/var/lib/hcimig-tools" ] && ok "the run from rc.local installs once, removes its two lines and the copies, and keeps the rest" || { fail "run from rc.local left something wrong"; cat "$RUNR/etc/rc.d/rc.local" "$RUNR/var/log/hcimig-vmtools.log"; ls -la "$RUNR/etc"; }

# 10. The platform takes its tools image out of the drive after a while:
#     the copy taken when it appeared (stage-tools) is what the adaptation uses.
ST=$T/stage
HCIMIG_TOOLS_SRC=$TOOLS HCIMIG_TOOLS_STAGE=$ST bash /src/bootimg/rootfs/usr/lib/hcimig/stage-tools > "$T/stage.out" 2>&1
[ -s "$ST/viostor/Win10/amd64/viostor.sys" ] && [ -s "$ST/VMOptimizationTools.exe" ] && [ -s "$ST/install.sh" ] && [ -s "$ST/VMOptimizationToolsLinux.tar.gz" ] && ok "a copy of the tools image is kept (drivers, both installers)" || fail "copy incomplete: $(ls "$ST" 2>/dev/null | tr '\n' ' ')"
[ ! -e "$ST/ModulesUpdate" ] && ok "the 150 MB module pack is left out of the copy" || fail "ModulesUpdate was copied"
grep -q "kept a copy" "$T/stage.out" && ok "said in the log" || fail "nothing logged: $(cat "$T/stage.out")"
winroot wst "$SYS10" "$SW10" 64
unset HCIMIG_TOOLS_DIR; TOOLS_STAGE=$ST; : > "$T/log"; REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
win_virtio "$R" "$H" ControlSet001 "$REG"
is "$WIN_VIRTIO" injected "with the image gone from the drive, the kept copy is used for the driver"
tools_firstboot_windows "$R" ControlSet001 "$REG"
is "$TOOLS_SCHEDULED" windows "and for the tools installer"
# No image and no copy: an incomplete source is never taken for one.
mkdir -p "$T/notools/other"; HCIMIG_TOOLS_SRC=$T/notools HCIMIG_TOOLS_STAGE=$T/stage2 bash /src/bootimg/rootfs/usr/lib/hcimig/stage-tools >/dev/null 2>&1
[ ! -e "$T/stage2" ] && ok "a CD that is not a tools image is not copied" || fail "copied something that is not a tools image"

# A system none of whose kernels has the VirtIO serial driver (CentOS 5,
# kernel 2.6.18): the platform's tools cannot run there. Nothing is placed
# and nothing is scheduled, so the job does not wait for a report.
lroot old5; rm -rf "$L/lib/modules"; mkdir -p "$L/lib/modules/2.6.18-164.el5/kernel/drivers/block" "$L/etc/rc.d/init.d"; : > "$L/lib/modules/2.6.18-164.el5/modules.dep"; : > "$L/lib/modules/2.6.18-164.el5/kernel/drivers/block/virtio_blk.ko"
rm -f "$L/usr/lib/systemd/systemd"; rmdir "$L/etc/systemd/system" "$L/etc/systemd"; printf '#!/bin/sh\ntouch /var/lock/subsys/local\n' > "$L/etc/rc.d/rc.local"; chmod +x "$L/etc/rc.d/rc.local"; cp "$L/etc/rc.d/rc.local" "$T/rc.local.before"
: > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L" > "$T/log" 2>&1
is "$TOOLS_SCHEDULED" "" "Linux without the VirtIO serial driver: tools not scheduled"
[ ! -e "$L/var/lib/hcimig-tools" ] && cmp -s "$T/rc.local.before" "$L/etc/rc.d/rc.local" && ok "Linux without the VirtIO serial driver: nothing placed, rc.local untouched" || fail "something was placed in a system that cannot run the tools"
grep -q 'not for this system' "$T/log" && ! grep -q 'RESULT tools=scheduled' "$T/log" && ok "the record says why, and does not tell the manager to wait" || fail "record: $(cat "$T/log")"
# The driver built into the kernel counts.
lroot builtin; rm -rf "$L/lib/modules/5.14.0-1/kernel"; echo 'kernel/drivers/char/virtio_console.ko' > "$L/lib/modules/5.14.0-1/modules.builtin"
: > "$T/log"; HCIMIG_TOOLS_DIR=$TOOLS tools_firstboot_linux "$L" > "$T/log" 2>&1
is "$TOOLS_SCHEDULED" linux "Linux with the VirtIO serial driver built in: tools scheduled"

# The VirtIO network driver (win_virtio_net): the cards are VirtIO while the
# VM copies, and the migrated Windows gets VirtIO cards only when it has
# netkvm, or gets it installed at its first start before the network
# settings are given back; else e1000.
TOOLS_STAGE=$T/no-stage; export HCIMIG_TOOLS_DIR=$TOOLS
applynet() { # what fix_windows does: disk driver, network driver, first-start script
  : > "$T/log"; REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_virtio "$R" "$H" ControlSet001 "$REG"
  win_virtio_net "$R" "$H" ControlSet001
  TOOLS_SCHEDULED=""; NET_SCHEDULED=${1:-}
  firstboot_windows "$R" ControlSet001 "$REG"
}
# N1. Windows Server 2022, nothing inside, tools image: staged, installed first thing.
winroot n1 "$SYS10" "$SW10" 64
applynet 1
is "$WIN_NETKVM" staged "no netkvm in Windows, tools image there: staged for the first start"
[ -s "$R/Windows/Drivers/hcimig-virtio/netkvm/netkvm.inf" ] && [ -s "$R/Windows/Drivers/hcimig-virtio/netkvm/netkvm.sys" ] && ok "the netkvm package is in the system" || fail "netkvm package missing"
is "$(cat "$R/Windows/Drivers/hcimig-virtio/netkvm/netkvm.sys" 2>/dev/null)" "netkvm Win10 amd64 sys" "the package for this Windows version and architecture"
RUN=$(tr -d '\r' < "$R/Windows/Temp/hcimig-firstboot/hcimig-run.cmd" 2>/dev/null)
lno() { printf '%s\n' "$RUN" | grep -n -F -- "$1" | head -1 | cut -d: -f1; }
[ -n "$(lno 'pnputil /add-driver "%NETKVM%" /install')" ] && [ -n "$(lno 'pnputil -i -a "%NETKVM%"')" ] && [ "$(lno 'pnputil /add-driver "%NETKVM%" /install')" -lt "$(lno 'call "%FB%\hcimig-net.cmd"')" ] && ok "netkvm is installed (pnputil, the form by Windows version) before the network settings are given back" || fail "run script: $RUN"
printf '%s\n' "$RUN" | grep -qx 'set NETKVM=%SystemRoot%\\Drivers\\hcimig-virtio\\netkvm\\netkvm.inf' && ok "the script names the package's path in the system" || fail "NETKVM path"
# N2. Only the network driver to install (tools and settings off): the script is still placed.
winroot n2 "$SYS10" "$SW10" 64
OPT=([guest_tools]=0); applynet ""; OPT=()
is "$FIRSTBOOT_PLACED" 1 "netkvm alone places the one-time script"
grep -q 'set LOG=%SystemRoot%\\Temp\\hcimig-net.log' "$R/Windows/Temp/hcimig-firstboot/hcimig-run.cmd" && ok "its log is the network log" || fail "log of the netkvm-only script"
# N3. Installed before the migration: present, nothing copied, nothing scheduled.
SYSN="$SYS10$(K "$S" ControlSet001 Services netkvm)[$S\\\\ControlSet001\\\\Services\\\\netkvm]\r\n\"Start\"=dword:00000003\r\n\r\n"
winroot n3 "$SYSN" "$SW10" 64; echo "vendor netkvm" > "$R/Windows/System32/drivers/NETKVM.SYS"
applynet ""
is "$WIN_NETKVM" present "netkvm.sys and its service: present"
is "$NETKVM_SCHEDULED" "" "present: nothing to install at the first start"
# N4. The file without its service is not taken for an installed driver.
winroot n4 "$SYS10" "$SW10" 64; echo x > "$R/Windows/System32/drivers/netkvm.sys"
applynet ""
is "$WIN_NETKVM" staged "netkvm.sys without its service: not counted as installed, staged instead"
# NM. The name the manager sets the guest type from: the build decides the
# year, ProductName does not (Windows 11 still says "Windows 10" there).
osname() { # PRODUCT BUILD INSTALLTYPE
  winroot nm "$SYS10" "$(NT 6.3 "\"ProductName\"=\"$1\"\r\n\"CurrentBuildNumber\"=\"$2\"\r\n\"EditionID\"=\"Ed\"\r\n\"InstallationType\"=\"$3\"\r\n")$CV"
  win_os_line "$R/Windows/System32/config/SOFTWARE"
}
is "$(osname 'Windows 10 Pro' 26100 Client)" 'Windows 11 Pro|26100|Ed' "Windows 11 is named Windows 11"
is "$(osname 'Windows 10 Pro' 19045 Client)" 'Windows 10 Pro|19045|Ed' "Windows 10 stays Windows 10"
is "$(osname 'Windows Server 2022 Datacenter' 26100 Server)" 'Windows Server 2025 Datacenter|26100|Ed' "Server 2025 that calls itself 2022"
is "$(osname 'Windows Server 2012 R2 Standard' 9600 'Server Core')" 'Windows Server 2012 R2 Standard|9600|Ed' "Server 2012 R2 keeps its name"
is "$(osname 'Windows 7 Professional' 7601 Client)" 'Windows 7 Professional|7601|Ed' "Windows 7 keeps its name"
# N5. Windows Server 2003 (5.2): no, whatever the image has.
SYS52="$SEL$(K "$S" ControlSet001 Control CriticalDeviceDatabase)"
SW52="$(NT 5.2 '"CurrentBuildNumber"="3790"\r\n')$CV"
winroot n5 "$SYS52" "$SW52"
applynet ""
is "$WIN_NETKVM" "" "Windows Server 2003: no VirtIO network card"
case "$WIN_NETKVM_WHY" in *"older than Vista"*"Microsoft's own signature"*) ok "the reason names the Windows version and the signature" ;; *) fail "why: $WIN_NETKVM_WHY" ;; esac
[ ! -d "$R/Windows/Drivers/hcimig-virtio/netkvm" ] || ! grep -q NETKVM "$R/Windows/Temp/hcimig-firstboot/hcimig-run.cmd" 2>/dev/null && ok "Server 2003: nothing scheduled for netkvm" || fail "netkvm scheduled on Server 2003"
# The card such a Windows gets: e1000 when it knows it, RTL8139 when that is
# the one it knows (Windows XP), also in a UTF-16 file; else e1000.
mkdir -p "$R/Windows/inf"; is "$(win_own_card "$R")" e1000 "no driver description at all: e1000"
printf '%%RTL8139.DeviceDesc%% = RTL8139.ndi, PCI\\VEN_10EC&DEV_8139\r\n' > "$R/Windows/inf/netrtsnt.inf"
is "$(win_own_card "$R")" rtl8139 "Windows XP: knows the RTL8139 and not the e1000"
printf '%%x%% = y, PCI\\VEN_8086&DEV_100F\r\n' > "$R/Windows/inf/oem1.inf"; is "$(win_own_card "$R")" rtl8139 "another Intel card does not count"
printf '%%E%% = e, PCI\\ven_8086&dev_100e\r\n' | sed 's/./&\x00/g' > "$R/Windows/inf/OEM2.INF"; is "$(win_own_card "$R")" e1000 "an e1000 driver a vendor added, in UTF-16: e1000"
# N6. The disk driver was installed before, netkvm was not: taken from the image.
SYSV="$SYS10$(K "$S" ControlSet001 Services viostor)[$S\\\\ControlSet001\\\\Services\\\\viostor]\r\n\"Start\"=dword:00000000\r\n\r\n"
winroot n6 "$SYSV" "$SW10" 64; echo x > "$R/Windows/System32/drivers/viostor.sys"
applynet ""
is "$WIN_VIRTIO/$WIN_NETKVM" present/staged "viostor installed, netkvm not: netkvm copied from the image"
[ -s "$R/Windows/Drivers/hcimig-virtio/netkvm/netkvm.inf" ] && ok "netkvm package copied on its own" || fail "netkvm not copied"
# N7. Nothing inside and no tools image: no, with the reason.
winroot n7 "$SYS10" "$SW10" 64
HCIMIG_TOOLS_DIR=$T/none applynet ""
is "$WIN_NETKVM" "" "no netkvm and no tools image: e1000"
case "$WIN_NETKVM_WHY" in *"no tools image"*) ok "the reason says there is no tools image" ;; *) fail "why: $WIN_NETKVM_WHY" ;; esac
unset HCIMIG_TOOLS_DIR

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
