#!/bin/sh
# Test the Windows network part of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# (the block between "# BEGIN winnet" and "# END winnet", with the one-time
# service of the "guesttools" block) in a container:
#   scripts/test-finalize-winnet.sh
# A directory stands in for the mounted Windows volume, with a SYSTEM hive
# made on the spot that holds the TCP/IP settings of the old adapters. The
# new VM's network cards are given through HCIMIG_LOCAL_MACS. What is
# checked is the decision, the record, and the text of the scripts placed
# for the first start. The Windows scripts themselves cannot run here:
# whether netsh on a real Windows takes them is a matter for the lab.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-winnet.sh --inside
fi
need="jq hivexget hivexsh hivexregedit python3 iconv"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/winnet.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0; WARNINGS=0; CUR=registry
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qF -- "$1" "$2" && ok "$3" || fail "$3 (missing: $1)"; }
lacks(){ grep -qF -- "$1" "$2" && fail "$3 (found: $1)" || ok "$3"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; WARNINGS=$((WARNINGS+1)); }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*" >> "$T/log"; }
mark() { local s=$1 st=$2; shift 2; echo "##hcimig step=$s status=$st msg=$*" >> "$T/log"; }
label_like() { :; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
eval "$(sed -n '/^ci() {/,/^}/p' "$FIN")"
for b in nics winwrite winvirtio guesttools cardaddrs linuxaddrs winnet guestaddrs; do
  eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"
done
type win_network >/dev/null 2>&1 && type firstboot_windows >/dev/null 2>&1 && ok "the winnet block loads on its own" || { fail "block not found"; exit 1; }

# An empty registry hive (the same maker as test-finalize-winvirtio.sh).
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"
python3 "$T/mkhive.py" "$T/probe.hive" && hivexsh "$T/probe.hive" <<<'ls' >/dev/null 2>&1 && ok "an empty hive can be made and read" || { fail "cannot make a registry hive"; exit 1; }

# Seeds for the SYSTEM hive: k writes a key and every key above it once,
# v a key with values; ms a multi-string, dw a number, sz a string.
S='HKEY_LOCAL_MACHINE\SYSTEM'
NETC='{4D36E972-E325-11CE-BFC1-08002BE10318}'
REGF=$T/seed.reg
declare -A KEYS
seed() { printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REGF"; KEYS=(); v Select "$(dw Current 1)"; }
k() { local p=$1 acc="" part IFS='\'; for part in $p; do acc="${acc:+$acc\\}$part"; [ -n "${KEYS[$acc]:-}" ] || { KEYS[$acc]=1; printf '[%s\\%s]\r\n\r\n' "$S" "$acc" >> "$REGF"; }; done; }
v() { local p=$1; shift; k "$p"; { printf '[%s\\%s]\r\n' "$S" "$p"; printf '%s\r\n' "$@"; printf '\r\n'; } >> "$REGF"; }
ms() { local n=$1; shift; printf '"%s"=hex(7):%s,00,00' "$n" "$(printf '%s\000' "$@" | iconv -f UTF-8 -t UTF-16LE | od -An -v -tx1 | tr -s ' \n' ',' | sed 's/^,//; s/,$//')"; }
dw() { printf '"%s"=dword:%08x' "$1" "$2"; }
sz() { printf '"%s"="%s"' "$1" "${2//\\/\\\\}"; }
TCPIP='ControlSet001\Services\Tcpip\Parameters\Interfaces'
# iface GUID DHCP "IPS" "MASKS" "GWS" "DNS" NAME [PNP]
iface() {
  v "$TCPIP\\$1" "$(dw EnableDHCP "$2")" "$(ms IPAddress $3)" "$(ms SubnetMask $4)" "$(ms DefaultGateway $5)" "$(sz NameServer "$6")"
  v "ControlSet001\\Control\\Network\\$NETC\\$1\\Connection" "$(sz Name "$7")" "$(sz PnPInstanceId "${8:-PCI\VEN_15AD&DEV_07B0&SUBSYS_07B015AD&REV_01\FF7B2E0}")"
}
B8='ff,ff,ff,ff,ff,ff,ff,ff' # (in the values of the network store)
G1='{11111111-1111-1111-1111-111111111111}'; G2='{22222222-2222-2222-2222-222222222222}'; G3='{33333333-3333-3333-3333-333333333333}'

# win NAME: a Windows volume with the seeded SYSTEM hive; JOB with $2.
win() {
  win_volume_begin; hive_session   # as fix_windows does for each
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/Windows/System32/config" "$R/Windows/Temp" "$R/Windows/System32/WindowsPowerShell/v1.0"; : > "$R/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
  python3 "$T/mkhive.py" "$R/Windows/System32/config/SYSTEM" && hivexregedit --merge --prefix "$S" "$R/Windows/System32/config/SYSTEM" "$REGF" 2>"$T/seed.err" || fail "$1: hive not made: $(cat "$T/seed.err")"
  H=$R/Windows/System32/config/SYSTEM
  JOB=$T/$1.json; printf '%s' "$2" > "$JOB"
  FB=$R/Windows/Temp/hcimig-firstboot; NETC_F=$FB/hcimig-net.cmd; RUNC_F=$FB/hcimig-run.cmd
}
# run: what fix_windows does (tools, network, one service, merge).
run() {
  : > "$T/log"; WARNINGS=0
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  tools_firstboot_windows "$R" ControlSet001
  win_network "$R" "$H" ControlSet001
  firstboot_windows "$R" ControlSet001 "$REG"
  if [ "$FIRSTBOOT_PLACED" = 1 ]; then
    hivexregedit --merge --prefix "$S" "$H" "$REG" 2>"$T/merge.err" || fail "the service lines do not merge: $(cat "$T/merge.err")"
  fi
  NET=$(tr -d "\r" 2>/dev/null < "$NETC_F"); RUNS=$(tr -d "\r" 2>/dev/null < "$RUNC_F")
}
nline() { printf '%s\n' "$NET" | grep -n -F -x -- "$1" | head -1 | cut -d: -f1; }
svc() { hivexget "$H" '\ControlSet001\Services\hcimig-vmtools' "$1" 2>/dev/null | tr -d '\r'; }
NOJOB='{"machine":{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:00:01"}]},"options":{}}'
TOOLS=$T/tools; mkdir -p "$TOOLS/viostor"; echo exe > "$TOOLS/VMOptimizationTools.exe"
export HCIMIG_TOOLS_DIR=$TOOLS

# 1. One fixed configuration, one card on the new VM: given back.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53,192.0.2.54" "Ethernet0"
win one "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_SCHEDULED" 1 "one card, one fixed configuration: scheduled"
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53,192.0.2.54)" "the RESULT text names the settings"
has 'network: fixed settings found: "Ethernet0": address 192.0.2.10/24, gateway 192.0.2.1, DNS 192.0.2.53 192.0.2.54' "$T/log" "the record names what was found"
has '##hcimig step=network status=ok msg=fixed IP settings scheduled for the first start: Ethernet0: 192.0.2.10/24' "$T/log" "the step ends ok with the settings"
is "$WARNINGS" 0 "no warning when everything is given back"
[ -s "$NETC_F" ] && [ "$(grep -c $'\r$' "$NETC_F")" = "$(wc -l < "$NETC_F")" ] && ok "the network script is there, with Windows line ends" || fail "network script missing or with Unix line ends"
printf '%s\n' "$NET" | grep -qx 'set MAC=FE-FC-FE-00-00-01' && printf '%s\n' "$NET" | grep -qx 'set OLD=Ethernet0' && printf '%s\n' "$NET" | grep -qx 'set IP1=192.0.2.10' && printf '%s\n' "$NET" | grep -qx 'call :card set1' && ok "the card is looked for by its new MAC address, in getmac's form" || fail "card lines: $NET"
S1='netsh interface ipv4 set address name="%NIC%" source=static address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 >> "%NLOG%" 2>&1 || set /a SBAD+=1'
D1='netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 >> "%NLOG%" 2>&1 || set /a SBAD+=1'
D2='netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 >> "%NLOG%" 2>&1 || set /a SBAD+=1'
[ -n "$(nline ':set1')" ] && [ "$(nline ':set1')" -lt "$(nline "$S1")" ] && [ "$(nline "$S1")" -lt "$(nline "$D1")" ] && [ "$(nline "$D1")" -lt "$(nline "$D2")" ] && ok "netsh: address, mask and gateway, then the DNS servers in their order (without validate= on old Windows)" || fail "netsh lines: $NET"
[ "$(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p' | grep -c '^netsh ')" = 3 ] && ok "nothing else is changed on the card" || fail "set1: $(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p')"
! printf '%s\n' "$NET" | grep -q -i 'wmic\|powershell' && ok "no wmic, no PowerShell" || fail "uses wmic or PowerShell"
printf '%s\n' "$NET" | grep -qxF "for /f \"tokens=1 delims=,\" %%a in ('getmac /v /fo csv /nh 2^>nul ^| find /i \"%MAC%\"') do set NIC=%%~a" && ok "the adapter's name comes from getmac by MAC address" || fail "getmac line: $(printf '%s\n' "$NET" | grep getmac)"
printf '%s\n' "$NET" | grep -qx 'if %TRY% GEQ 60 exit /b 1' && printf '%s\n' "$NET" | grep -qx 'ping -n 11 127.0.0.1 >nul' && ok "it waits for the card up to 60 times 10 seconds" || fail "no bounded wait for the card"
HAVE='if not errorlevel 1 if exist "%FB%\hcimig-net-%1.ok" goto card_have'
[ "$(nline 'call :has %IP1%')" -lt "$(nline "$HAVE")" ] && [ "$(nline "$HAVE")" -lt "$(nline 'call :%1')" ] && ok "a card that has the address and was finished at an earlier start is left alone" || fail "no check before changing"
# The lab, release 144 (a domain controller, 2026-12-11): Windows restarted itself seconds into
# its first start; netsh had put the first address on the card and then answered "A system
# shutdown is in progress" for the second address and the DNS server. At the next start the
# script saw the first address and changed nothing: the VM ran without its second address and
# without its DNS server. Refused calls are counted, and only a card whose calls all went
# through is marked as finished.
! printf '%s\n' "$NET" | grep -qxF 'if not errorlevel 1 goto card_have' && ok "the first address alone does not make a card finished" || fail "a card with only its first address is still left alone"
printf '%s\n' "$NET" | sed -n '/^:card_ok$/,/^exit \/b 0$/p' | grep -qxF 'echo done > "%FB%\hcimig-net-%1.ok"' && ok "the card is marked only when everything was set" || fail "no mark at card_ok"
[ "$(printf '%s\n' "$NET" | grep -c '^set SBAD=0$')" = 2 ] && [ "$(printf '%s\n' "$NET" | grep -cxF 'if %WBAD% EQU 0 if %SBAD% EQU 0 goto card_ok')" = 2 ] && ok "a set counts as done only when the address is listed and no netsh call was refused" || fail "refused calls are not looked at: $(printf '%s\n' "$NET" | grep -n SBAD)"
SET1=$(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p')
[ "$(printf '%s\n' "$SET1" | grep '^netsh ' | grep -c 'address\|dnsservers')" = "$(printf '%s\n' "$SET1" | grep -c '^netsh .*|| set /a SBAD+=1$')" ] && ok "every netsh call for an address or a DNS server is counted when it is refused" || fail "uncounted netsh call: $SET1"
printf '%s\n' "$NET" | grep -qxF 'if %WBAD% EQU 0 ping -n 61 127.0.0.1 >nul' && printf '%s\n' "$NET" | grep -q 'were refused twice' && ok "after refused calls it waits a minute before the second set, and says FAILED when they are refused again" || fail "no wait after refused calls"
printf '%s\n' "$NET" | grep -qxF 'if not defined FB set FB=%SystemRoot%\Temp\hcimig-firstboot' && ok "the folder of the marks is known also when the script is run by itself" || fail "FB is not set"
printf '%s\n' "$NET" | grep -qxF 'netsh interface ipv4 show addresses name="%NIC%" 2>nul | findstr /r /c:"[ :]%1 *$" >nul' && ok "the address is checked on that card only, whole (192.0.2.1 is not 192.0.2.10)" || fail "check line: $(printf '%s\n' "$NET" | grep findstr)"
[ "$(printf '%s\n' "$NET" | grep -c '^call :%1$')" = 2 ] && printf '%s\n' "$NET" | grep -q 'FAILED: %IP1% is not on "%NIC%" two minutes after the second netsh' && ok "checked after netsh, tried once more, and a failure is said" || fail "no check after netsh"
# Windows lists a set address some seconds later (the lab, 2026-12-06: both cards "FAILED" with
# their settings in place): after each netsh the script waits for it, looking every 3 seconds.
[ "$(printf '%s\n' "$NET" | grep -c '^call :has %IP1%$')" = 1 ] && printf '%s\n' "$NET" | grep -qxF 'call :waithas %IP1% 20' && printf '%s\n' "$NET" | grep -qxF 'call :waithas %IP1% 40' \
  && [ "$(nline 'call :waithas %IP1% 20')" -gt "$(nline 'call :%1')" ] && printf '%s\n' "$NET" | grep -qxF ':waithas' && printf '%s\n' "$NET" | grep -qxF 'if %WTRY% GTR %2 exit /b 1' && printf '%s\n' "$NET" | grep -qxF 'ping -n 4 127.0.0.1 >nul' \
  && ok "after netsh the script waits for the address (up to 1 min, then 2 min after the second set) before it says FAILED" || fail "no wait for the address after netsh"
printf '%s\n' "$NET" | grep -q 'RESULT set: %NOK% of 1 card' && printf '%s\n' "$NET" | grep -q 'RESULT not all set' && printf '%s\n' "$NET" | grep -qxF 'set NLOG=%SystemRoot%\Temp\hcimig-net.log' && ok "its log is %SystemRoot%\\Temp\\hcimig-net.log and ends with a RESULT line" || fail "no RESULT line"
# The order in the one-time script: network first, then the tools, then the removal.
RN() { printf '%s\n' "$RUNS" | grep -n -F -x -- "$1" | head -1 | cut -d: -f1; }
CALLN='if defined PARTS if exist "%FB%\hcimig-net.cmd" call "%FB%\hcimig-net.cmd"'
[ -n "$(RN "$CALLN")" ] && [ "$(RN "$CALLN")" -lt "$(RN 'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"')" ] && [ "$(RN 'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"')" -lt "$(RN 'cd /d "%SystemRoot%\Temp\hcimig-vmtools"')" ] && [ "$(RN 'cd /d "%SystemRoot%\Temp\hcimig-vmtools"')" -lt "$(RN 'VMOptimizationTools.exe /quiet >> "%LOG%" 2>&1')" ] && ok "one script: the network settings first, then the tools" || fail "order: $RUNS"
# A second go after the platform's installer, for a card that had no driver at the first (the
# lab, 2026-12-15, Windows 7): the script is kept only when a card went without its settings.
KEEPN='if defined NBAD if not "%NBAD%"=="0" if exist "%FB%\hcimig-net.cmd" copy /y "%FB%\hcimig-net.cmd" "%FB%\hcimig-net-again.cmd" >nul'
AGAIN='if defined PARTS if exist "%FB%\hcimig-net-again.cmd" call "%FB%\hcimig-net-again.cmd"'
[ "$(RN "$CALLN")" -lt "$(RN "$KEEPN")" ] && [ "$(RN "$KEEPN")" -lt "$(RN 'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"')" ] && ok "the network part is kept when a card went without its settings" || fail "not kept for a second go"
[ "$(RN ':installed')" -lt "$(RN "$AGAIN")" ] && [ "$(RN "$AGAIN")" -lt "$(RN '%REP% ok %TRY% %RC% na <nul >> "%LOG%" 2>&1')" ] && [ "$(printf '%s\n' "$RUNS" | grep -cxF "$AGAIN")" = 2 ] && ok "it runs again after the platform's installer, before the report that needs the network" || fail "no second go after the tools"
printf '%s\n' "$RUNS" | grep -B2 -xF "$AGAIN" | grep -qxF 'if defined PARTS if exist "%FB%\hcimig-net-again.cmd" setlocal' && [ "$(printf '%s\n' "$RUNS" | grep -cxF 'if defined NAGAIN endlocal')" = 2 ] && ok "with counters of its own" || fail "the second go shares its counters with the tools part"
printf '%s\n' "$NET" | grep -qxF 'if defined NAGAIN if %TRY% GEQ 12 exit /b 1' && ok "the second go waits two minutes for the card, not ten" || fail "no shorter wait"
[ "$(printf '%s\n' "$RUNS" | tail -1)" = 'rd /s /q "%FB%" >nul 2>&1' ] && printf '%s\n' "$RUNS" | grep -qx 'sc delete hcimig-vmtools >> "%LOG%" 2>&1' && ok "it removes its service and, last, its own folder" || fail "removal: $(printf '%s\n' "$RUNS" | tail -3)"
is "$(svc Start)" 2 "one one-time service, started at boot"
is "$(svc ObjectName)" LocalSystem "under the system account"
is "$(svc ImagePath)" '%SystemRoot%\System32\cmd.exe /c start "hcimig" /min %SystemRoot%\System32\cmd.exe /c %SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd' "it runs the one script"

# 1b. The job keeps the source's MAC addresses: the settings are tied to the
# source's address, which the card gets at the switch to the VM's own disk
# (it has another while the adaptation runs).
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win keepmac "$NOJOB"
OPT=([keep_mac]=1); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
is "$NET_SCHEDULED" 1 "keep MAC: scheduled"
printf '%s\n' "$NET" | grep -qx 'set MAC=00-50-56-AA-00-01' && ok "keep MAC: the card is looked for by the source's address" || fail "keep MAC: $(printf '%s\n' "$NET" | grep '^set MAC')"
has "network: the new VM keeps the source's MAC addresses" "$T/log" "keep MAC: the record says so"
# A VM that already has the source's address (made by hand with it): the same, without the note.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win keepmacsame "$NOJOB"
OPT=([keep_mac]=1); HCIMIG_LOCAL_MACS="00:50:56:AA:00:01" run; OPT=()
printf '%s\n' "$NET" | grep -qx 'set MAC=00-50-56-AA-00-01' && ok "keep MAC, VM made with the address: unchanged" || fail "keep MAC same: $(printf '%s\n' "$NET" | grep '^set MAC')"
lacks "network: the new VM keeps the source's MAC addresses" "$T/log" "keep MAC, VM made with the address: no note"

# The new VM has one card more while it copies (option copy_mac): the settings go to the system's own one.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win copycard "$NOJOB"
OPT=([copy_mac]="FE:FC:FE:00:00:09"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:09 fe:fc:fe:00:00:01" run; OPT=()
is "$NET_SCHEDULED" 1 "a card for the copy: scheduled"
printf '%s\n' "$NET" | grep -qix 'set MAC=FE-FC-FE-00-00-01' && ok "a card for the copy: the settings go to the system's own card" || fail "a card for the copy: $(printf '%s\n' "$NET" | grep '^set MAC')"

# 2. DHCP only: nothing to give back; the tools are placed as before.
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet0"; v "$TCPIP\\$G2" "$(dw EnableDHCP 1)"
win dhcp "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "dhcp (nothing to restore)" "DHCP only: said so"
is "$NET_SCHEDULED" "" "DHCP only: nothing scheduled"
[ ! -e "$NETC_F" ] && ! printf '%s\n' "$RUNS" | grep -q 'hcimig-net' && ok "DHCP only: no network script, the one-time script has no network part" || fail "network part without fixed settings"
is "$FIRSTBOOT_PLACED" 1 "the tools still get their one-time service"
is "$WARNINGS" 0 "DHCP only: no warning"

# 3. Two cards, addresses per card known from the agent inside the source.
#    The registry's order is not the cards' order: the address decides.
seed
iface "$G1" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B"
iface "$G2" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "10.1.0.53" "LAN-A"
iface "$G3" 0 "198.51.100.9" "255.255.255.0" "198.51.100.1" "" "Old card"
AGENT='{"machine":{"platform":"windows","nics":[{"name":"LAN-A","mac":"00:50:56:aa:00:01","addrs":["10.1.0.5/24","fe80::1/64"]},{"name":"LAN-B","mac":"00:50:56:aa:00:02","addrs":["10.2.0.5/16"]}]},"options":{}}'
win agent "$AGENT"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
is "$NET_SCHEDULED" 1 "two cards with the agent's addresses: scheduled"
is "$NET_RESULT" "scheduled (LAN-B: 10.2.0.5/16; LAN-A: 10.1.0.5/24 gw 10.1.0.1 dns 10.1.0.53)" "both cards in the RESULT line"
[ "$(printf '%s\n' "$NET" | grep -A2 -x 'set MAC=FE-FC-FE-00-00-02' | grep -cx 'set OLD=LAN-B')" = 1 ] && [ "$(printf '%s\n' "$NET" | grep -A2 -x 'set MAC=FE-FC-FE-00-00-01' | grep -cx 'set OLD=LAN-A')" = 1 ] && ok "each configuration goes to the card that had its address on the source (card 1 -> new card 1)" || fail "pairing: $NET"
printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit/p' | grep -q 'address=10.2.0.5 mask=255.255.0.0 >>' && ok "a configuration without a gateway sets none" || fail "no-gateway card: $NET"
has 'no card of the source had 198.51.100.9' "$T/log" "a fixed configuration on no card of the source (an old adapter) is named and left alone"
lacks '198.51.100.9 mask' "$NETC_F" "and it is not applied"
# The same from a machine read from the boot image: those addresses are the image's.
win bootimg "$(echo "$AGENT" | jq -c '.machine.boot_image = true')"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
is "$NET_SCHEDULED" "" "addresses reported from the boot image are not taken for the system's"

# 4. Two cards and nothing to tell them apart: nothing applied, all named.
seed
iface "$G1" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "10.1.0.53" "LAN-A"
iface "$G2" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B"
win twoblind '{"machine":{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:00:01"},{"name":"Network adapter 2","mac":"00:50:56:aa:00:02"}]},"options":{}}'
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
is "$NET_SCHEDULED" "" "two cards, no addresses per card: nothing scheduled"
case "$NET_RESULT" in "not-restored (this VM has 2 network cards and nothing says which"*) ok "the RESULT says why" ;; *) fail "RESULT: $NET_RESULT" ;; esac
has 'WARN: network: not given back, set it on the console after the first start: "LAN-A": address 10.1.0.5/24, gateway 10.1.0.1, DNS 10.1.0.53' "$T/log" "the record names the first configuration to type"
has 'WARN: network: not given back, set it on the console after the first start: "LAN-B": address 10.2.0.5/16, gateway none, DNS none' "$T/log" "and the second"
has '##hcimig step=network status=skip msg=fixed IP settings not given back' "$T/log" "the step ends as not done, with the reason"
[ ! -e "$NETC_F" ] && ok "no network script" || fail "network script placed although the cards cannot be told apart"
# One card but two different configurations: the same answer.
win oneblind "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "not-restored (this VM has one network card and the system has 2 different"*) ok "one card, two different configurations: not guessed" ;; *) fail "RESULT: $NET_RESULT" ;; esac

# 4b. Two cards of a machine read from the boot image: the image says where
#     each card sits and what it is, Windows where the card of each
#     configuration sat, and in the registry's order they are the other way
#     round. The words of XP and Server 2003 are in the system's language.
C1='PCI\VEN_8086&DEV_100F&SUBSYS_075015AD&REV_01\3&61AAA01&0&28'; C2='PCI\VEN_8086&DEV_100F&SUBSYS_075015AD&REV_01\3&61AAA01&0&30'; C3='PCI\VEN_14E4&DEV_1648&SUBSYS_0&REV_10\4&1&0&30'
at() { v "ControlSet001\\Enum\\$1" "$(sz LocationInformation "$2")"; } # DEVICE PLACE
NOWWHERE='{"machine":{"platform":"windows","boot_image":true,"nics":[{"name":"eth0","mac":"00:50:56:aa:00:01","addrs":["192.0.2.200/24"],"pci":"0000:0b:06.0 8086:100f"},{"name":"eth1","mac":"00:50:56:aa:00:02","pci":"0000:0b:05.0 8086:100f"}]},"options":{}}'
two() { seed; iface "$G1" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "10.1.0.53" "LAN-A" "$C1"; iface "$G2" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B" "${1:-$C2}"; }
macs() { printf '%s\n' "$NET" | grep -A2 -x "set MAC=$1" | sed -n 's/^set OLD=//p'; }
for w in 'PCI-Bus 11, Geraet 5, Funktion 0|PCI-Bus 11, Geraet 6, Funktion 0' '@system32\drivers\pci.sys,#65536;PCI bus %1, device %2, function %3;(11,5,0)|@system32\drivers\pci.sys,#65536;PCI bus %1, device %2, function %3;(11,6,0)'; do
  two; at "$C1" "${w%|*}"; at "$C2" "${w#*|}"; win "placed${#w}" "$NOWWHERE" # a folder is made fresh once in a run
  OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
  is "$(macs FE-FC-FE-00-00-02)/$(macs FE-FC-FE-00-00-01)" "LAN-A/LAN-B" "read from the boot image, each configuration goes to the card in its place (${w%%[ ,]*})"
  has '"LAN-A" was the source'"'"'s card 2 (the card at the same place of its PCI bus: 0000:0b:05.0 8086:100f): its settings go to the new card 2 (fe:fc:fe:00:00:02)' "$T/log" "and the record says why"
done
blind() { win unplaced "$NOWWHERE"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run; }
two; at "$C1" 'PCI bus 11, device 5, function 0'; blind
is "$NET_SCHEDULED/$NET_RESULT" '/not-restored (this VM has 2 network cards and nothing says which fixed configuration belongs to which card ("LAN-B" fits none of the source'"'"'s cards by its place on the PCI bus))' "one whose place is not known: nothing is given back, and the reason is said"
two "$C3"; at "$C1" 'PCI bus 11, device 5, function 0'; at "$C3" 'PCI bus 11, device 6, function 0'; blind
is "$(macs FE-FC-FE-00-00-02)/$(macs FE-FC-FE-00-00-01)" "LAN-A/" "another card in the same place (hardware changed since) is not taken for it"
has 'WARN: network: not given back: "LAN-B": address 10.2.0.5/16, gateway none, DNS none: the boot image sees no such network card (14e4:1648) in this machine. If the server still uses this address, set it by hand' "$T/log" "and its settings are said"
two; at "$C1" 'PCI bus 11, device 5, function 0'; at "$C2" 'PCI bus 11, device 5, function 0'; blind
case "$NET_SCHEDULED/$NET_RESULT" in '/not-restored'*"two different fixed configurations belong to the source's card 2"*) ok "two configurations for one place: not guessed" ;; *) fail "one place twice: $NET_RESULT" ;; esac
two; iface "$G3" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B old" "$C3"; at "$C1" 'PCI bus 11, device 5, function 0'; at "$C2" 'PCI bus 11, device 6, function 0'; at "$C3" 'PCI bus 3, device 1, function 0'; win replaced "$NOWWHERE"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
is "$(macs FE-FC-FE-00-00-02)/$(macs FE-FC-FE-00-00-01)" "LAN-A/LAN-B" "the same settings on a card that was replaced do not stand in the way"

# 5. Several addresses, two gateways, three DNS servers on one interface;
#    the same settings also on the adapter of earlier hardware (counted once).
seed
iface "$G1" 0 "192.0.2.10 192.0.2.11 198.51.100.7" "255.255.255.0 255.255.255.0 255.255.255.128" "192.0.2.1 192.0.2.2" "192.0.2.53 192.0.2.54,192.0.2.55" "Ethernet0"
iface "$G2" 0 "192.0.2.10 192.0.2.11 198.51.100.7" "255.255.255.0 255.255.255.0 255.255.255.128" "192.0.2.1 192.0.2.2" "192.0.2.53 192.0.2.54,192.0.2.55" "Ethernet 2"
win multi "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 192.0.2.11/24 198.51.100.7/25 gw 192.0.2.1,192.0.2.2 dns 192.0.2.53,192.0.2.54,192.0.2.55)" "several addresses: all in the RESULT line"
has 'the same settings as "Ethernet0" (an adapter of earlier hardware): counted once' "$T/log" "the same settings on the old adapter count once"
SET1=$(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p')
EXP=':set1
netsh interface ipv4 set address name="%NIC%" source=static address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 >> "%NLOG%" 2>&1 || set /a SBAD+=1
netsh interface ipv4 add address name="%NIC%" address=192.0.2.11 mask=255.255.255.0 >> "%NLOG%" 2>&1 || call :has 192.0.2.11 || set /a SBAD+=1
netsh interface ipv4 add address name="%NIC%" address=198.51.100.7 mask=255.255.255.128 >> "%NLOG%" 2>&1 || call :has 198.51.100.7 || set /a SBAD+=1
netsh interface ipv4 add route prefix=0.0.0.0/0 interface="%NIC%" nexthop=192.0.2.2 >> "%NLOG%" 2>&1
netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 >> "%NLOG%" 2>&1 || set /a SBAD+=1
netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 >> "%NLOG%" 2>&1 || set /a SBAD+=1
netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.55 index=3 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.55 index=3 >> "%NLOG%" 2>&1 || set /a SBAD+=1
exit /b 0'
[ "$SET1" = "$EXP" ] && ok "netsh: first address with the first gateway, the other addresses, the second gateway as a default route, the DNS servers in order" || fail "set1 was:
$SET1"
is "$(printf '%s\n' "$NET" | grep -c '^call :card ')" 1 "one card is set, once"

# 6. WINS servers, the connection's DNS suffix, NetBIOS off and DNS
#    registration off are given back at the first start (no WARN); a VLAN id
#    set in the card's driver stays a warning that says what to do; a team
#    adapter is not a card. Metrics set by hand go with the settings (seen
#    on the lab: a Windows 7 set up with netsh has gateway metric 1).
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
v "$TCPIP\\$G1" "$(dw InterfaceMetric 15)" "$(sz Domain corp.example)" "$(ms DefaultGatewayMetric 5)" "$(dw RegistrationEnabled 0)"
v "ControlSet001\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$G1" "$(ms NameServerList 192.0.2.40 192.0.2.41)" "$(dw NetbiosOptions 2)"
v "ControlSet001\\Control\\Class\\$NETC\\0007" "$(sz NetCfgInstanceId "$G1")" "$(sz VlanID 30)"
v "ControlSet001\\Control\\Class\\$NETC\\0008" "$(sz NetCfgInstanceId "$G3")"
iface "$G2" 0 "10.9.9.9" "255.255.255.0" "" "" "Team1" 'COMPOSITEBUS\MS_IMPLAT_MP\5&1'
win notes "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_SCHEDULED" 1 "the card's settings are still given back"
has 'network: also given back on "Ethernet0" at the first start, each checked there afterwards: WINS servers 192.0.2.40 192.0.2.41; DNS suffix of the connection corp.example; NetBIOS over TCP/IP off; its addresses not registered in DNS' "$T/log" "WINS, suffix, NetBIOS and DNS registration: an INFO line says they are given back"
has "WARN: network: given back on \"Ethernet0\" except: VLAN id 30 was set in the old card's driver and the new card does not carry it: put the new VM's card on a network with VLAN 30 on the platform" "$T/log" "the VLAN id stays a warning, and it says what to do"
lacks 'type these by hand' "$T/log" "nothing that is given back is called 'type by hand'"
grep WARN "$T/log" > "$T/warns"
lacks 'WINS servers' "$T/warns" "WINS servers are not in a warning"
lacks 'DNS suffix' "$T/warns" "the suffix is not in a warning"
has 'netsh interface ipv4 set winsservers name="%NIC%" source=static address=192.0.2.40 >> "%NLOG%" 2>&1' "$NETC_F" "the first WINS server is set with netsh"
has 'netsh interface ipv4 add winsservers name="%NIC%" address=192.0.2.41 index=2 >> "%NLOG%" 2>&1' "$NETC_F" "the second one is added in its place"
has 'if defined NGUID reg add "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" /v Domain /t REG_SZ /d corp.example /f >> "%NLOG%" 2>&1' "$NETC_F" "the suffix is written into the new adapter's own key, only when its id is known"
has 'if defined NGUID reg add "HKLM\SYSTEM\CurrentControlSet\Services\NetBT\Parameters\Interfaces\Tcpip_%NGUID%" /v NetbiosOptions /t REG_DWORD /d 2 /f' "$NETC_F" "NetBIOS over TCP/IP off on the new adapter"
has '/v RegistrationEnabled /t REG_DWORD /d 0 /f' "$NETC_F" "DNS registration off on the new adapter"
printf '%s\n' "$NET" | grep -qxF "for /f \"tokens=2 delims={}\" %%g in ('getmac /v /fo csv /nh 2^>nul ^| find /i \"%MAC%\"') do set NGUID={%%g}" && ok "the new adapter's id comes from getmac's transport name, by MAC address" || fail "guid line: $(printf '%s\n' "$NET" | grep NGUID)"
printf '%s\n' "$NET" | grep -qxF 'reg query "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" >nul 2>&1 || set NGUID=' && ok "an id whose key is not there is not used" || fail "no key check for NGUID"
# A new VM started without its network (or whose card has no link): getmac
# gives its name and MAC address, and "Media disconnected" for the
# transport name. The id is then found by the name.
BYNAME='for /f "tokens=4 delims={}" %%g in ('"'"'reg query "HKLM\SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}" /s /f "%NIC%" /d /e 2^>nul ^| find /i "\Connection"'"'"') do set NGUID={%%g}& set /a NGN+=1'
GUIDSUB=$(printf '%s\n' "$NET" | sed -n '/^:guid$/,/^exit \/b 0$/p')
GL() { printf '%s\n' "$GUIDSUB" | grep -n -F -x -- "$1" | head -1 | cut -d: -f1; }
[ -n "$(GL "$BYNAME")" ] && [ "$(GL 'if defined NGUID goto guid_key')" -lt "$(GL "$BYNAME")" ] && [ "$(GL "$BYNAME")" -lt "$(GL 'if not "%NGN%"=="1" set NGUID=')" ] && [ "$(GL 'if not "%NGN%"=="1" set NGUID=')" -lt "$(GL ':guid_key')" ] && ok "a card without a link: its id comes from the registry by its name, when one connection has that name" || fail "by name: $GUIDSUB"
is "$(printf '%s\n' 'HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}\{A1B2C3D4-0000-1111-2222-333344445555}\Connection' | tr -s '{}' '\n\n' | sed -n 4p)" "A1B2C3D4-0000-1111-2222-333344445555" "the fourth part of the key's name is the card's id"
is "$(printf '%s\n' '"Ethernet 2","Red Hat VirtIO Ethernet Adapter","FE-FC-FE-00-00-01","Media disconnected"' | grep -c '[{}]')" 0 "getmac's line of such a card has no id in it"
[ -n "$(nline 'call :card set1')" ] && [ "$(nline 'call :card set1')" -lt "$(nline 'if defined NIC call :more1')" ] && ok "the other settings come after the card was found and has its address" || fail "more1 call: $NET"
MORE1=$(printf '%s\n' "$NET" | sed -n '/^:more1$/,/^exit \/b 0$/p')
for w in 'WINS server 192.0.2.40' 'WINS server 192.0.2.41' 'DNS suffix of the connection corp.example' 'NetBIOS over TCP/IP off' 'its addresses not registered in DNS'; do
  printf '%s\n' "$MORE1" | grep -qF "hcimig: network: done: \"%NIC%\" has $w >>" && printf '%s\n' "$MORE1" | grep -qF "hcimig: network: FAILED: \"%NIC%\" has not got $w, see" && ok "checked afterwards and logged: $w" || fail "no check for $w"
done
printf '%s\n' "$MORE1" | grep -qxF 'netsh interface ipv4 show winsservers name="%NIC%" 2>nul | findstr /r /c:"[ :]192.0.2.40 *$" >nul 2>&1 && set XOK=1' && printf '%s\n' "$MORE1" | grep -qxF 'reg query "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" /v Domain 2>nul | find /i " corp.example" >nul 2>&1 && set XOK=1' && ok "the checks read what Windows has (netsh show, reg query)" || fail "check lines: $MORE1"
printf '%s\n' "$MORE1" | grep -qxF 'if %XWAIT% LSS 10 goto more1_look' && printf '%s\n' "$MORE1" | grep -qxF 'if %XTRY% LSS 2 goto more1_set' && ok "it waits up to 30 s for them, and sets them once more" || fail "no wait in more1"
printf '%s\n' "$NET" | grep -q 'RESULT not all set: %NOK% of 1 card(s) have their fixed addresses, %NXBAD% other setting(s) FAILED' && printf '%s\n' "$NET" | grep -qxF 'if %NBAD% EQU 0 if %NXBAD% EQU 0 echo %DATE% %TIME% hcimig: network: RESULT set: %NOK% of 1 card(s) have their fixed settings >> "%NLOG%"' && ok "a setting that failed makes the RESULT 'not all set'" || fail "RESULT lines: $(printf '%s\n' "$NET" | grep RESULT)"
has 'address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 gwmetric=5 >>' "$NETC_F" "the gateway's metric goes with the gateway"
has 'netsh interface ipv4 set interface interface="%NIC%" metric=15 >>' "$NETC_F" "the interface metric set by hand is given back"
has 'not given back (not a network card but a virtual adapter (COMPOSITEBUS: a team' "$T/log" "a team adapter is named and not applied"
lacks '10.9.9.9' "$NETC_F" "the team's address is not put on the card"

# 6b. A domain controller: its own address as IPv6 DNS server (dcpromo sets
#     ::1). Given back with netsh at the first start: no warning at all.
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "127.0.0.1,192.0.2.11" "Ethernet0"
v "ControlSet001\\Services\\Tcpip6\\Parameters\\Interfaces\\$G1" "$(sz NameServer '::1')"
win dc "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$WARNINGS" 0 "a domain controller with the IPv6 DNS server ::1: no warning"
has 'network: also given back on "Ethernet0" at the first start, each checked there afterwards: IPv6 DNS servers ::1' "$T/log" "the IPv6 DNS server is named as given back"
has 'netsh interface ipv6 set dnsservers name="%NIC%" source=static address=::1 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv6 set dnsservers name="%NIC%" source=static address=::1 >> "%NLOG%" 2>&1' "$NETC_F" "the cmd sets it with netsh ipv6 (and without validate= for Windows that does not know it)"
has 'netsh interface ipv6 show dnsservers name="%NIC%" 2>nul | findstr /r /i /c:"[ :]::1 *$" >nul 2>&1' "$NETC_F" "and checks it afterwards"
printf '%s\n' "$NET" | grep -qx 'call :guid' && fail "an interface id is looked for without need" || ok "no interface id is needed for it"
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns 127.0.0.1,192.0.2.11)" "the RESULT text is as before"

# 6c. IPv6 DNS servers written long, several, and one that is not an address.
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "" "" "Ethernet0"
v "ControlSet001\\Services\\Tcpip6\\Parameters\\Interfaces\\$G1" "$(sz NameServer '2001:0DB8:0000:0000:0000:0000:0000:0053 2001:db8:0:1:0:0:0:53,fe80::1%12')"
win dc6 "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
has 'IPv6 DNS servers 2001:db8::53 2001:db8:0:1::53' "$T/log" "IPv6 addresses are written short"
has 'netsh interface ipv6 add dnsservers name="%NIC%" address=2001:db8:0:1::53 index=2 validate=no' "$NETC_F" "the second is added in its place"
has 'findstr /r /i /c:"[ :]2001:db8:0:1::53 *$" >nul' "$NETC_F" "checked in its short form"
has 'is not an IPv6 address; left out' "$T/log" "a value with a zone is left out, said"
lacks 'fe80::1%12' "$NETC_F" "and it is not in the script"
is "$(wn_ip6_str "$(wn_ip6_hex 2001:db8:0:1:0:0:1:53)")" "2001:db8:0:1::1:53" "short form: the longest zero run"
is "$(wn_ip6_str "$(wn_ip6_hex 2001:db8:1:1:1:1:1:1)" single)" "2001:db8:1:1:1:1:1:1" "short form: no zero run, nothing shortened"
is "$(wn_ip6_str "$(wn_ip6_hex 2001:db8::1:1:1:1:1)")" "2001:db8:0:1:1:1:1:1" "short form: a lone zero group stays (RFC 5952)"
is "$(wn_ip6_str "$(wn_ip6_hex 2001:db8::1:1:1:1:1)" single)" "2001:db8::1:1:1:1:1" "the other form Windows may print"
wn_ip6_hex '1:2:3' >/dev/null && fail "a short address is taken" || ok "an address with too few groups is not taken"
wn_ip6_hex '1::2::3' >/dev/null && fail "two :: taken" || ok "an address with two :: is not taken"

# 6d. A fixed IPv6 address in the system's persistent store: found and given
#     back. LUID of NetLuidIndex 5, IfType 6: 0000000500000600 (little-endian).
NSI6='ControlSet001\Control\Nsi\{eb004a01-9b1a-11d4-9123-0050047759bc}\10'
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
v "ControlSet001\\Control\\Class\\$NETC\\0007" "$(sz NetCfgInstanceId "$G1")" "$(dw NetLuidIndex 5)" "$(dw '*IfType' 6)"
v "$NSI6" '"000000000500000600200100db8000000000000000000000010"=hex:40,00'
win ip6odd "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$WARNINGS" 0 "a value name of another form is not taken for an address"
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
v "ControlSet001\\Control\\Class\\$NETC\\0007" "$(sz NetCfgInstanceId "$G1")" "$(dw NetLuidIndex 5)" "$(dw '*IfType' 6)"
A6="hex:$B8,10,00,00,00,10,00,00,00,40,ff,ff,ff"
v "$NSI6" "\"000000050000060020010db8000000000000000000000010\"=$A6" "\"0000000500000600fe800000000000000000000000000001\"=$A6" "\"0000000900000600fd00000000000000000000000000beef\"=$A6"
win ip6fixed "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
has 'network: also given back on "Ethernet0" at the first start, each checked there afterwards: fixed IPv6 address(es) 2001:db8::10/64' "$T/log" "a fixed IPv6 address of the card is given back"
[ -n "$(nline 'netsh interface ipv6 add address interface="%NIC%" address=2001:db8::10/64 store=persistent >> "%NLOG%" 2>&1')" ] && ok "with netsh, for good" || fail "no IPv6 address is set: $(grep ipv6 "$NETC_F")"
has 'network: settings of a card that this Windows no longer knows are left alone: address fd00::beef/64' "$T/log" "one of no known interface is named on its own"
is "$WARNINGS" 0 "and none of it is a warning"
lacks 'fe80::1' "$T/log" "a link-local address is not named"

# 6e. Windows older than Vista: its netsh knows neither "interface ipv4" nor
#     the word address=, and nothing about IPv6 DNS servers. The addresses,
#     the DNS and the WINS servers go into its own words; what is kept in
#     the registry goes there too.
G=$G1; seed
iface "$G" 0 "192.0.2.10 192.0.2.11" "255.255.255.0 255.255.255.0" "192.0.2.1 192.0.2.2" "192.0.2.53,192.0.2.54" "Ethernet0"
v "$TCPIP\\$G" "$(sz Domain corp.example)" "$(ms DefaultGatewayMetric 0 20)" "$(dw InterfaceMetric 30)"
v "ControlSet001\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$G" "$(ms NameServerList 192.0.2.40 192.0.2.41)" "$(dw NetbiosOptions 2)"
v "ControlSet001\\Services\\Tcpip6\\Parameters\\Interfaces\\$G" "$(sz NameServer '2001:db8::53')"
win xp "$NOJOB"; : > "$R/Windows/System32/getmac.exe"
wn_old() { echo 1; }
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_SCHEDULED" 1 "before Vista: scheduled"
printf '%s\n' "$NET" | grep -n 'interface ipv4\|dnsservers\|winsservers\|validate=\|[^d]address=' && fail "before Vista: words its netsh does not know" || ok "before Vista: no word its netsh does not know"
for l in 'netsh interface ip set address name="%NIC%" source=static addr=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 gwmetric=1 >> "%NLOG%" 2>&1 || set /a SBAD+=1' \
  'netsh interface ip add address name="%NIC%" addr=192.0.2.11 mask=255.255.255.0 >> "%NLOG%" 2>&1 || call :has 192.0.2.11 || set /a SBAD+=1' \
  'netsh interface ip add address name="%NIC%" gateway=192.0.2.2 gwmetric=20 >> "%NLOG%" 2>&1' \
  'netsh interface ip set dns name="%NIC%" source=static addr=192.0.2.53 >> "%NLOG%" 2>&1 || set /a SBAD+=1' \
  'netsh interface ip add dns name="%NIC%" addr=192.0.2.54 index=2 >> "%NLOG%" 2>&1 || set /a SBAD+=1' \
  'netsh interface ip show address name="%NIC%" 2>nul | findstr /r /c:"[ :]%1 *$" >nul' \
  'netsh interface ip set wins name="%NIC%" source=static addr=192.0.2.40 >> "%NLOG%" 2>&1' \
  'netsh interface ip add wins name="%NIC%" addr=192.0.2.41 index=2 >> "%NLOG%" 2>&1' \
  'netsh interface ip show wins name="%NIC%" 2>nul | findstr /r /c:"[ :]192.0.2.41 *$" >nul 2>&1 || set /a XBAD+=1'; do
  [ -n "$(nline "$l")" ] && ok "before Vista: ${l%% >*}" || fail "before Vista: missing: $l"
done
# reg.exe of XP puts tabs between name, kind and value, and knows no /f.
IFX='HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%'
for l in "if defined NGUID reg add \"$IFX\" /v InterfaceMetric /t REG_DWORD /d 30 /f >> \"%NLOG%\" 2>&1" "reg query \"$IFX\" /v InterfaceMetric 2>nul | find \"0x1e\" >nul 2>&1 || set /a XBAD+=1" \
  "reg query \"$IFX\" /v Domain 2>nul | find /i \"corp.example\" >nul 2>&1 || set /a XBAD+=1"; do
  [ -n "$(nline "$l")" ] && ok "before Vista: ${l%% 2>*}" || fail "before Vista: missing: $l"
done
has 'network: also given back on "Ethernet0" at the first start, each checked there afterwards: WINS servers 192.0.2.40 192.0.2.41; DNS suffix of the connection corp.example; NetBIOS over TCP/IP off; interface metric 30' "$T/log" "before Vista: the other settings are given back too"
has 'WARN: network: given back on "Ethernet0" except: IPv6 DNS servers 2001:db8::53 (type them by hand' "$T/log" "before Vista: IPv6 DNS servers are named to type"
# Without a gateway: "none", or one that the card has already would stay.
seed; iface "$G" 0 "192.0.2.10" "255.255.255.0" "" "" "Ethernet0"; win xpnogw "$NOJOB"; : > "$R/Windows/System32/getmac.exe"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ -n "$(nline 'netsh interface ip set address name="%NIC%" source=static addr=192.0.2.10 mask=255.255.255.0 gateway=none >> "%NLOG%" 2>&1 || set /a SBAD+=1')" ] && ok "before Vista: no gateway" || fail "before Vista, no gateway: $(printf '%s\n' "$NET" | grep 'set address')"
# XP Home and Windows 2000 have no getmac: nothing there finds the new card.
rm "$R/Windows/System32/getmac.exe"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "not-restored (this Windows has no getmac.exe, with which its first start finds the new card)" "without getmac: said before the first start, not after it"
has 'WARN: network: not given back, set it on the console after the first start: "Ethernet0": address 192.0.2.10/24' "$T/log" "without getmac: the settings are named to type"
eval "$(sed -n '/^wn_old() {/,/^}/p' "$FIN")"
mkdir -p "$T/xpsw/config"; python3 "$T/mkhive.py" "$T/xpsw/config/SOFTWARE"
printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion]\r\n"CurrentVersion"="5.2"\r\n"CurrentBuildNumber"="3790"\r\n\r\n' > "$T/sw.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$T/xpsw/config/SOFTWARE" "$T/sw.reg" 2>/dev/null
is "$(wn_old "$T/xpsw/config/SYSTEM")" 1 "Server 2003 (5.2, build 3790) is found older than Vista"
is "$(wn_old "$H")" 0 "without a SOFTWARE hive: not taken for old"

seed; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "" "" "Team1" 'COMPOSITEBUS\MS_IMPLAT_MP\5&1'
win teamonly "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "settings on a team only: not restored, with the reason" ;; *) fail "RESULT: $NET_RESULT" ;; esac

# A card of XenServer / XCP-ng (its driver's own bus) is a card.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0" 'XENVIF\VEN_XSC000&DEV_NET&REV_09000008\0'
win xencard "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)" "a card of XenServer or XCP-ng: its settings are given back"

# So is one that a maker's own bus driver shows to Windows (the on-board cards of many servers:
# Broadcom NetXtreme II, QLogic, Mellanox): nothing made by software.
BUS='B06BDRV\L2ND&PCI_163914E4&SUBSYS_02351028&REV_20\5&2A4B7DEF&0&2005010'
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN" "${BUS}0"
win buscard '{"machine":{"platform":"windows","boot_image":true,"nics":[{"name":"eno1","mac":"00:50:56:aa:00:01","addrs":["192.0.2.200/24"]}]},"options":{}}'; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)" "a card behind its maker's bus driver, read from the boot image: its settings are given back"
iface "$G2" 0 "198.51.100.9" "255.255.255.0" "" "" "Backup" "${BUS}1"; at "${BUS}0" 'PCI bus 1, device 0, function 0'; at "${BUS}1" 'PCI bus 1, device 0, function 1'
win buscards '{"machine":{"platform":"windows","boot_image":true,"nics":[{"name":"eno1","mac":"00:50:56:aa:00:01","pci":"0000:01:00.1 14e4:1639"},{"name":"eno2","mac":"00:50:56:aa:00:02","pci":"0000:01:00.0 14e4:1639"}]},"options":{}}'; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01 fe:fc:fe:00:00:02" run
is "$(macs FE-FC-FE-00-00-02)/$(macs FE-FC-FE-00-00-01)" "LAN/Backup" "two of them: each by its place on the PCI bus, where Windows says it"
# A Windows that ran on a computer once still has the settings of the cards that it had there. A VM
# has no such card, and the boot image says which cards a machine has: of two adapters the one that
# cannot be there is not taken for the card, and nothing is asked for it.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; iface "$G2" 0 "198.51.100.9" "255.255.255.0" "198.51.100.1" "" "Board" "${BUS}0"
win wascomputer "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT/$WARNINGS" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)/0" "a VM that was a computer once: the settings of its own card are given back"
has 'network: "Board" is none of the source'"'"'s cards today' "$T/log" "and those of the computer's card are in the record"
hascard() { win "$1" '{"machine":{"platform":"windows","boot_image":true,"nics":[{"name":"eth0","mac":"00:50:56:aa:00:01","pci":"0000:03:00.0 '"$2"'"}]},"options":{}}'; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; }
hascard wascomputer2 15ad:07b0
is "$NET_RESULT/$WARNINGS" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)/1" "the same VM read from the boot image, which says what its card is"
has 'WARN: network: not given back: "Board": address 198.51.100.9/24, gateway 198.51.100.1, DNS none: the boot image sees no such network card (14e4:1639) in this machine' "$T/log" "the other one is told: the image may have no driver for a card"
hascard hadcard 14e4:1639
is "$NET_RESULT/$WARNINGS" "scheduled (Board: 198.51.100.9/24 gw 198.51.100.1)/1" "a computer whose card in a slot is gone: the settings of the one on its board"
hascard othercard 8086:1521
case "$NET_RESULT" in "not-restored (this VM has one network card and the system has 2 different fixed configurations"*) ok "a card that is neither of the two: nothing is chosen" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; v "$TCPIP\\$G2" "$(dw EnableDHCP 0)" "$(ms IPAddress 198.51.100.9)" "$(ms SubnetMask 255.255.255.0)"
win nodevice "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "not-restored (this VM has one network card and the system has 2 different fixed configurations"*) ok "one of which Windows does not say the device can be the card: nothing is chosen" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G2" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Board" "${BUS}0"; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"
hascard sameaddr 15ad:07b0
is "$NET_RESULT/$WARNINGS" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)/0" "a card that was replaced and kept its address: counted once, by the card that is there"

# 6c. A team the source's agent listed as a card. IDs: Windows' own team, one
#     of a card maker (any other id), a VPN client's adapter.
LBFO='COMPOSITEBUS\MS_IMPLAT_MP\5&1'; OTHER='ROOT\XYZTEAM\0000'
listed() { # ADDR...: the agent's list, one card per argument (addresses with commas)
  local a i=0 o=""
  for a in "$@"; do i=$((i+1)); o="$o${o:+,}{\"name\":\"C$i\",\"mac\":\"00:50:56:aa:00:0$i\",\"addrs\":[\"$(printf '%s' "$a" | sed 's/,/","/g')\"]}"; done
  printf '{"machine":{"platform":"windows","nics":[%s]},"options":{}}' "$o"
}
teams() { # NAME LIST MACS: runs with the interfaces of the seed
  win "$1" "$2"; OPT=(); HCIMIG_LOCAL_MACS="$3" run
}
for id in "$LBFO" "$OTHER"; do
  seed; iface "$G2" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Team1" "$id"
  teams "team${id%%\\*}" "$(listed 192.0.2.10/24,fe80::1/64 169.254.7.7/16)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
  is "$NET_RESULT" "scheduled (Team1: 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53)" "a team the agent listed as a card gets its settings on the new card (${id%%\\*})"
  is "$WARNINGS" 0 "and nothing is left to type"; has 'FE-FC-FE-00-00-01' "$NETC_F" "on the card made for it"; lacks 'set MAC=FE-FC-FE-00-00-02' "$NETC_F" "and on no other"
done
teams team2 "$NOJOB" "fe:fc:fe:00:00:01"
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "without an agent's list: as before, named" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G1" 0 "198.51.100.9" "255.255.255.0" "" "" "Backup"; iface "$G2" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Team1" "$LBFO"
teams team3 "$(listed 192.0.2.10/24 198.51.100.9/24)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
is "$NET_RESULT" "scheduled (Backup: 198.51.100.9/24; Team1: 192.0.2.10/24 gw 192.0.2.1)" "a team beside a card: both"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "10.9.9.1" "" "VPN" 'ROOT\NET\0000'
teams vpn1 "$(listed 192.0.2.10/24 10.9.9.9/24)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)" "a VPN beside a card with fixed settings stays out"; lacks '10.9.9.9' "$NETC_F" "its address is on no card"
has 'not given back (not a network card but a virtual adapter (ROOT: a team' "$T/log" "and it is named"
seed; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "10.9.9.1" "" "VPN" 'ROOT\NET\0000'
teams vpn2 "$(listed 192.0.2.77/24 10.9.9.9/24)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "a VPN beside a card with DHCP stays out" ;; *) fail "RESULT: $NET_RESULT" ;; esac
# Two cards behind a maker's bus driver, one of them without a gateway, and a USB card beside one
# in a slot: the agent lists cards, and the settings of each are its own.
for id in "$BUS" 'MLX4\CONNECTX-3_ETH&22E315B3\6&1A2B3C4D&0&'; do
  seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN" "${id}0"; iface "$G2" 0 "198.51.100.9" "255.255.255.0" "" "" "Backup" "${id}1"
  teams "bus${id%%\\*}" "$(listed 192.0.2.10/24 198.51.100.9/24)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
  is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1; Backup: 198.51.100.9/24)" "two cards behind a maker's bus driver (${id%%\\*}): both"; is "$WARNINGS" 0 "and nothing is left to type"
done
# A bus can have a number for its name: NVIDIA's, for the cards of its boards, and the one of
# Windows' own virtual Wi-Fi. Which of the two it is, the driver has said (Characteristics).
said() { v "ControlSet001\\Control\\Class\\$NETC\\000$1" "$(sz NetCfgInstanceId "$2")" "$(dw Characteristics "$3")"; } # KEY GUID WHAT
NVNET='{1A3E09BE-1E45-494B-9174-D7385B45BBF5}\NVNET_DEV0373\4&2F4EE4D9&0&0'
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN" "${NVNET}0"; iface "$G2" 0 "198.51.100.9" "255.255.255.0" "" "" "Backup" "${NVNET}1"; said 7 "$G1" 132; said 8 "$G2" 132
teams nvnet "$(listed 192.0.2.10/24 198.51.100.9/24)" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
is "$NET_RESULT/$WARNINGS" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1; Backup: 198.51.100.9/24)/0" "two cards behind a bus driver with a number for its name: both"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; iface "$G2" 0 "192.168.137.1" "255.255.255.0" "" "" "Hosted" '{5D624F94-8850-40C3-A3FA-A4FD2080BAF3}\VWIFIMP_WFD\5&1'; said 7 "$G1" 132; said 8 "$G2" 9
win hosted "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)" "Windows' own adapter of virtual Wi-Fi is no card"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; iface "$G2" 0 "198.51.100.9" "255.255.255.0" "" "" "Machine" 'USB\VID_0BDA&PID_8153\0001'
teams usb1 "$(jq -c --arg g "$G2" '.machine.nics[1].guid = $g' <<<"$(listed 192.0.2.10/24 198.51.100.9/24)")" "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1; Machine: 198.51.100.9/24)" "a USB card that the agent names as a card of the machine: its settings too"; is "$WARNINGS" 0 "and nothing is left to type"
# An adapter of a program that the agent left out of its list: nobody has to type its
# address (the lab, 2026-12-25: "look at the new VM" for a PC with DHCP and a VPN).
seed; iface "$G2" 0 "192.0.2.1" "255.255.255.0" "" "" "VMnet1" 'ROOT\VMWARE\0000'
teams prog1 "$(listed 192.0.2.77/24)" "fe:fc:fe:00:00:01"
is "$NET_RESULT" "dhcp (nothing to restore)" "a card with DHCP beside an adapter of a program: nothing to give back"
is "$WARNINGS" 0 "and nothing to look at"; has 'an adapter of a program (a VPN, virtual machines), nothing to give back: "VMnet1"' "$T/log" "the adapter is in the log"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "LAN"; iface "$G2" 0 "198.51.100.1" "255.255.255.0" "" "" "VMnet1" 'ROOT\VMWARE\0000'
teams prog2 "$(listed 192.0.2.10/24)" "fe:fc:fe:00:00:01"
is "$NET_RESULT" "scheduled (LAN: 192.0.2.10/24 gw 192.0.2.1)" "beside a card with fixed settings: the card gets its own"; is "$WARNINGS" 0 "and nothing is said of the program's adapter"
seed; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "10.9.9.1" "" "VPN" 'ROOT\NET\0000'
teams prog2g "$(listed 192.0.2.77/24)" "fe:fc:fe:00:00:01"
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "with a gateway it may be a card maker's team: named" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G2" 0 "192.0.2.10" "255.255.255.0" "" "" "USB LAN" 'USB\VID_0BDA&PID_8153\0001'
teams prog2u "$(listed 192.0.2.77/24)" "fe:fc:fe:00:00:01"
case "$NET_RESULT" in not-restored*) ok "a USB card is no program's adapter: named" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G2" 0 "192.0.2.1" "255.255.255.0" "" "" "vEthernet (WSL)" 'ROOT\VMS_MP\0000'
for p in vmware hyperv nutanix scp; do
  teams "prog-$p" "{\"machine\":{\"platform\":\"$p\",\"nics\":[{\"name\":\"1\",\"mac\":\"00:50:56:aa:00:01\"}]},\"options\":{}}" "fe:fc:fe:00:00:01"
  is "$NET_RESULT $WARNINGS" "dhcp (nothing to restore) 0" "a VM read through its platform ($p) with DHCP and WSL: nothing to give back"
done
teams prog-boot '{"machine":{"platform":"windows","boot_image":true,"nics":[{"name":"eth0","mac":"00:50:56:aa:00:01","addrs":["192.0.2.200/24"]}]},"options":{}}' "fe:fc:fe:00:00:01"
case "$NET_RESULT" in not-restored*) ok "from the boot image nobody listed the cards: named" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G2" 0 "192.0.2.1" "255.255.255.0" "" "" "VMnet1" 'ROOT\VMWARE\0000'
teams prog3 "$(listed 169.254.7.7/16)" "fe:fc:fe:00:00:01"
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "no card of the source had an address: a person looks" ;; *) fail "RESULT: $NET_RESULT" ;; esac
seed; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "10.9.9.1" "" "Team1" "$LBFO"
teams prog4 "$(listed 192.0.2.77/24)" "fe:fc:fe:00:00:01"
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "a team that is not in use beside a card: named" ;; *) fail "RESULT: $NET_RESULT" ;; esac

# 7. Switched off in Settings.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
win off "$NOJOB"
OPT=([restore_ip]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
is "$NET_RESULT" "off (switched off in Settings)" "switched off: said so"
[ ! -e "$NETC_F" ] && ! printf '%s\n' "$RUNS" | grep -q hcimig-net && ok "switched off: no network script" || fail "network script although switched off"
has '##hcimig step=network status=skip msg=switched off in Settings' "$T/log" "switched off: the step is skipped"
# 7b. Off for another reason than Settings: said as what it is.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
win offtest "$NOJOB"
OPT=([restore_ip]=0 [restore_ip_why]=test); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
is "$NET_RESULT" "off (a test VM is not given the source's addresses)" "off in a test VM: said as that, not as a setting"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
win offjob "$NOJOB"
OPT=([restore_ip]=0 [restore_ip_why]=job); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
is "$NET_RESULT" "off (switched off for this machine)" "off for one machine: said as that"
# Both off: no service at all.
win bothoff "$NOJOB"; OPT=([restore_ip]=0 [guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
[ "$FIRSTBOOT_PLACED" = "" ] && [ ! -e "$RUNC_F" ] && ! hivexsh "$H" <<<'cd \ControlSet001\Services\hcimig-vmtools' >/dev/null 2>&1 && ok "network and tools off: no one-time service, no script" || fail "service placed with nothing to do"

# 8. Tools switched off, network on: the one service is still placed.
win toolsoff "$NOJOB"
OPT=([guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; OPT=()
is "$TOOLS_SCHEDULED" "" "tools off: not scheduled"
is "$NET_SCHEDULED" 1 "network on: scheduled"
is "$FIRSTBOOT_PLACED" 1 "the one-time service is placed for the network alone"
is "$(svc Start)" 2 "and registered in the system"
[ ! -e "$R/Windows/Temp/hcimig-vmtools" ] && ! printf '%s\n' "$RUNS" | grep -q 'VMOptimizationTools\|Temp.hcimig-vmtools' && ok "no tools part and no tools copy" || fail "tools part without tools: $RUNS"
printf '%s\n' "$RUNS" | grep -qxF 'set LOG=%SystemRoot%\Temp\hcimig-net.log' && ok "the removal is logged in the network log" || fail "LOG: $RUNS"
EXPR='@echo off
rem Placed by hcimig at migration: runs once at the first start on the new platform:
rem the fixed network settings first, then the platform guest tools; then it removes itself.
setlocal
set LOG=%SystemRoot%\Temp\hcimig-net.log
set FB=%SystemRoot%\Temp\hcimig-firstboot
set OWN=ok
set OFF=no
set PARTS=1
ver | find " 5." >nul && set OWN=none
if not exist "%SystemRoot%\System32\icacls.exe" set OWN=none
if "%OWN%"=="ok" icacls "%FB%" /setowner *S-1-5-32-544 /T /Q >> "%LOG%" 2>&1 || set OWN=failed
if "%OWN%"=="ok" icacls "%FB%" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed
if "%OWN%"=="ok" icacls "%FB%" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F /Q >> "%LOG%" 2>&1 || set OWN=failed
if "%OWN%"=="ok" icacls "%FB%\*" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed
if "%OWN%"=="none" echo %DATE% %TIME% hcimig: first start: this Windows is older than Vista or has no icacls: the rights of %FB% stay as the adaptation left them (set offline: %OFF%) >> "%LOG%"
if "%OWN%"=="failed" echo %DATE% %TIME% hcimig: first start: the rights of %FB% could not be limited to the system account and the Administrators (icacls, see above; set offline: %OFF%). No guest tools install, no report to the manager, no uninstall of the old platform tools. Install the tools by hand >> "%LOG%"
if "%OWN%"=="failed" if "%OFF%"=="no" set PARTS=
if not defined PARTS echo %DATE% %TIME% hcimig: first start: the rights were not set offline either, so nothing at all is run from %FB%: the fixed network settings, the disk policy, the shadow storage and the device settings are not done. Do them by hand >> "%LOG%"
if defined PARTS if exist "%FB%\hcimig-net.cmd" call "%FB%\hcimig-net.cmd"
if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"
:remove
cd /d "%SystemRoot%\Temp"
sc config hcimig-vmtools start= disabled >> "%LOG%" 2>&1
sc delete hcimig-vmtools >> "%LOG%" 2>&1
reg delete "HKLM\SYSTEM\CurrentControlSet\Services\hcimig-vmtools" /f >nul 2>&1
rd /s /q "%FB%" >nul 2>&1'
[ "$RUNS" = "$EXPR" ] && ok "the whole one-time script for the network alone, as expected" || fail "run script was:
$RUNS"

# 9. A card name with characters cmd would read never gets into the script.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "" "" 'Eth & x %PATH% ^|<>!'
win names "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
printf '%s\n' "$NET" | grep -qx 'set OLD=Eth  x PATH ' && ! grep '^set OLD=' "$NETC_F" | grep -q '[&|<>^!%]' && ok "a card name is cleaned before it is written into the script" || fail "OLD line: $(printf '%s\n' "$NET" | grep '^set OLD')"
# A value that is not an address never gets in either.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1&calc" "8.8.8.8 & x" "E"
win values "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
! grep -q 'calc\|& x' "$NETC_F" && grep -q 'address=8.8.8.8 validate=no' "$NETC_F" && ok "only IPv4 addresses from the registry are written into the script" || fail "net script: $(cat "$NETC_F")"

# 10. No card on the new VM.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "" "" "E"
win nocard "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="" run
is "$NET_RESULT" "not-restored (this VM has no network card)" "no card on the new VM: said so"

# 11. The adaptation says the RESULT after the registry was changed, and
#     the merged hive holds the service when both parts are there.
grep -q 'log "RESULT network=\$NET_RESULT"' "$FIN" && grep -q 'RESULT network=not-restored (the registry could not be changed)' "$FIN" && ok "fix_windows writes the RESULT line, and a failed registry change is not called scheduled" || fail "RESULT line not written by fix_windows"
[ "$(grep -c 'win_network "\$P" "\$hive" "\$cs"' "$FIN")" = 1 ] && [ "$(grep -n 'win_network "\$P"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "fix_windows reads the network settings before it places the one service" || fail "fix_windows order"

# The check after the cutover: a first-start script WITHOUT a tools install
# says once to the manager that the system is up, when the manager gave the
# job a report code; with a tools install the install's own "start" says it.
UPLINE='if exist "%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" %REP% up 0 na na na <nul >> "%LOG%" 2>&1'
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win upreport "$NOJOB"
OPT=([guest_tools]=0 [tools_report_token]=0123456789abcdef0123456789abcdef [tools_report_job]=job1 [tools_report_url]="https://192.0.2.5:8443")
HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$TOOLS_SCHEDULED" "" "up report: no tools install is scheduled (guest_tools=0)"
is "$NET_SCHEDULED" 1 "up report: the network settings are scheduled, so there is a first-start script"
[ -n "$(RN "$UPLINE")" ] && [ "$(RN "$CALLN")" -lt "$(RN "$UPLINE")" ] && [ "$(RN "$UPLINE")" -lt "$(RN ':remove')" ] && ok "up report: sent once, after the network part and before the script removes itself" || fail "up report: line missing or out of place: $RUNS"
LATE='if not "%OWN%"=="failed" if exist "%FB%\hcimig-late.flag" if exist "%FB%\report.conf" "%FB%\hcimig-report.exe" later "%FB%" %REP% <nul >> "%LOG%" 2>&1'
[ -n "$(RN "$LATE")" ] && [ "$(RN ':late')" -lt "$(RN "$LATE")" ] && [ "$(RN "$LATE")" -lt "$(RN 'sc delete hcimig-vmtools >> "%LOG%" 2>&1')" ] && [ -n "$(RN 'if exist "%FB%\hcimig-late.flag" goto late')" ] && ok "up report: one that reached nobody is said again later, before the script removes itself" || fail "up report: no later report: $RUNS"
printf '%s\n' "$RUNS" | grep -qxF 'set REP=rem' && printf '%s\n' "$RUNS" | grep -qF 'if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.ps1" set REP=' && ok "up report: without the settings or the reporter the line does nothing" || fail "up report: REP is not guarded"
printf '%s\n' "$RUNS" | grep -qF 'icacls "%FB%\report.conf" /inheritance:r /grant:r *S-1-5-18:F *S-1-5-32-544:F' && ok "up report: the report code is readable by SYSTEM and Administrators only, or removed" || fail "up report: no icacls line"
[ -s "$FB/report.conf" ] && grep -qx 'job=job1' "$FB/report.conf" && grep -qx 'token=0123456789abcdef0123456789abcdef' "$FB/report.conf" && [ -s "$FB/hcimig-report.ps1" ] && ok "up report: the settings and the reporter are placed" || fail "up report: report.conf or hcimig-report.ps1 missing"
has 'first start: the new system reports to the manager (https://192.0.2.5:8443) when the new VM can reach it' "$T/log" "up report: the record says so"
lacks 'step=tools status=fact key=report' "$T/log" "up report: it is not recorded as a report of the tools install"
! printf '%s\n' "$RUNS" | grep -q 'VMOptimizationTools' && ok "up report: nothing of the tools install is in the script" || fail "up report: tools lines in a script without a tools install"
# No report code from the manager: nothing is sent, nothing is placed.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win upnone "$NOJOB"
OPT=([guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ -z "$(RN "$UPLINE")$(RN ':late')" ] && [ ! -e "$FB/report.conf" ] && [ ! -e "$FB/hcimig-report.ps1" ] && ok "no report code: no line, no settings, no reporter" || fail "no report code: something was placed"
# A report code that does not look as expected: placed nowhere, said.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win upbad "$NOJOB"
OPT=([guest_tools]=0 [tools_report_token]='x;y' [tools_report_job]=job1 [tools_report_url]="https://192.0.2.5:8443"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ ! -e "$FB/report.conf" ] && grep -qF 'first start: the new system: the report settings from the manager do not look as expected; nothing is reported' "$T/log" && ok "a report code that looks wrong is not written into the system" || fail "a bad report code was placed, or nothing was said"
# With a tools install: its own reports say that the system is up; no second word.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win uptools "$NOJOB"
OPT=([tools_report_token]=0123456789abcdef0123456789abcdef [tools_report_job]=job1 [tools_report_url]="https://192.0.2.5:8443"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
if [ "$TOOLS_SCHEDULED" = windows ]; then
  [ -z "$(RN "$UPLINE")" ] && printf '%s\n' "$RUNS" | grep -qF '%REP% start 0 na na %N%' && [ -s "$FB/report.conf" ] && ok "with a tools install: its \"start\" report is the word, no \"up\" besides" || fail "with a tools install: an \"up\" line too, or no start report"
else
  ok "with a tools install: not scheduled in this test's Windows (nothing to compare)"
fi

# The new VM's network gives its card an address of its own (a subnet of an SCP tenant). The
# lab, 2026-12-14: a Windows 7 got the source's address back there and nothing reached it.
SUBN='"cidr":"198.51.100.0/24","gw":"198.51.100.1","dhcp":true'
seed; iface "$G1" 0 "192.0.2.10 192.0.2.11" "255.255.255.0 255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win cardip "$NOJOB"
OPT=([card_addrs]="[{\"ip\":\"198.51.100.23\",$SUBN}]"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (Ethernet0: 198.51.100.23/24 gw 198.51.100.1 dns 192.0.2.53)" "an address chosen for the card: that one is scheduled, with the source's DNS servers"
printf '%s\n' "$NET" | grep -qF 'source=static address=198.51.100.23 mask=255.255.255.0 gateway=198.51.100.1 ' && printf '%s\n' "$NET" | grep -qx 'set IP1=198.51.100.23' && ok "and set by the script, with the subnet's gateway" || fail "chosen address: $(printf '%s\n' "$NET" | grep 'address=')"
! printf '%s\n' "$NET" | grep -q '192\.0\.2\.1[01]\|192\.0\.2\.1 ' && ok "nothing of the source's addresses or gateway is left in the script" || fail "old address in the script"
has 'also had the address(es) 192.0.2.11 on the source: not set on the new VM' "$T/log" "a further address of the source is named"
win cardsame "$NOJOB"
OPT=([card_addrs]='[{"ip":"192.0.2.10","cidr":"192.0.2.0/24","gw":"192.0.2.1"}]'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "the source's own address chosen: everything as it was"
is "$WARNINGS" 0 "and no warning"
win cardin "$NOJOB"
OPT=([card_addrs]='[{"cidr":"192.0.2.0/24","gw":"192.0.2.1","dhcp":true}]'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "no address chosen and the source's is in the subnet: given back"
win cardout "$NOJOB"
OPT=([card_addrs]="[{$SUBN}]"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "platform ("*) ok "no address chosen and the source's does not fit: the card keeps DHCP" ;; *) fail "result: $NET_RESULT" ;; esac
[ ! -e "$NETC_F" ] && ok "and no network script is placed" || fail "a network script is there"
has 'DNS 192.0.2.53. Set by hand what it still needs' "$T/log" "what is not set is named"
win cardnodhcp "$NOJOB"
OPT=([card_addrs]='[{"cidr":"198.51.100.0/24","gw":"198.51.100.1"}]'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
has 'which is not in the new network 198.51.100.0/24: the new VM is not reachable' "$T/log" "a subnet without DHCP and no address chosen: said"
win cardbad "$NOJOB"
OPT=([card_addrs]='[{"ip":"1.2.3.4 & calc","cidr":"198.51.100.0/24"}]'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
! printf '%s\n' "$NET" | grep -q calc && ok "an address that is none never reaches the script" || fail "calc in the script"
is "$(ca_mask 25) $(ca_mask 8) $(ca_mask 32)" "255.255.255.128 255.0.0.0 255.255.255.255" "masks"
ca_in 10.1.2.3 10.0.0.0/8 && ! ca_in 11.0.0.1 10.0.0.0/8 && ca_in 198.51.100.129 198.51.100.128/25 && ! ca_in 198.51.100.127 198.51.100.128/25 && ok "an address in a network or not" || fail "ca_in"
# A Linux keeps its own files: told, not changed.
: > "$T/log"; WARNINGS=0; GUEST_ADDRS="192.0.2.10"; OPT=([card_addrs]="[{\"ip\":\"198.51.100.23\",$SUBN}]"); ca_linux
is "$WARNINGS" 0 "a Linux with a fixed address that does not fit: no warning while the platform's tools will set it"
has 'the platform'"'"'s tools set the network'"'"'s address once they are installed' "$T/log" "the record says who sets it"
mkdir -p "$R/etc/shop" "$R/etc/network"; echo 'listen 192.0.2.10:80' > "$R/etc/shop/shop.conf"; printf 'iface eth0 inet static\n\taddress 192.0.2.10/24\n' > "$R/etc/network/interfaces"
: > "$T/log"; ca_linux; has 'RESULT old-addr-in=/etc/shop/shop.conf' "$T/log" "a program's file that names the old address is listed, its network settings are not"
OPT+=([guest_tools]=0); ca_linux
is "$WARNINGS" 1 "without the tools install: a warning"
has 'fixed address(es) 192.0.2.10 in its own network settings' "$T/log" "which names the address"
WARNINGS=0; GUEST_ADDRS="198.51.100.23"; ca_linux; GUEST_ADDRS="198.51.100.40"; OPT=([card_addrs]="[{$SUBN}]"); ca_linux; GUEST_ADDRS=""; ca_linux; GUEST_ADDRS=192.0.2.10; OPT=([card_addrs]="[{$SUBN},{}]"); ca_linux; OPT=(); ca_linux
is "$WARNINGS" 0 "none when it fits, when it uses DHCP, when a card's network is not known, or with no such networks"
GUEST_ADDRS=""

# A person gave the new VM's card another address: it is on another network than the source.
NEWA='{"set":true,"ip":"198.51.100.23","cidr":"198.51.100.0/25","gw":"198.51.100.1","was":"192.0.2.10"}'
addrs() { : > "$T/log2"; GUEST_ADDRS=""; ga_windows "$H"; log() { echo "[finalize] $*" >> "$T/log2"; }; wn_new_said "$H" "$R"; ga_result; log() { echo "[finalize] $*" >> "$T/log"; }; } # as fix_windows does when the registry took it
chosen() { OPT=([card_addrs]="[$1]"); [ $# = 1 ] || OPT+=(["${2%%=*}"]="${2#*=}"); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run; addrs; } # ENTRIES [OPTION=VALUE]
win ch1 "$NOJOB"; mkdir -p "$R/Windows/System32/drivers/etc" "$R/Windows/System32/inetsrv/config"
printf '# 192.0.2.10 old\r\n192.0.2.100 other\r\n' > "$R/Windows/System32/drivers/etc/hosts"; printf '<binding protocol="http" bindingInformation="192.0.2.10:80:" />\r\n' > "$R/Windows/System32/inetsrv/config/applicationHost.config"
chosen "$NEWA"
is "$NET_RESULT" "scheduled (Ethernet0: 198.51.100.23/25 gw 198.51.100.1 dns 192.0.2.53)" "another address chosen: set, with the source's DNS servers"
has 'RESULT new-addrs=192.0.2.10=198.51.100.23' "$T/log2" "the manager is told what became what"
has 'RESULT addrs=198.51.100.23' "$T/log2" "before the start the new address is looked for"; lacks '192.0.2.11' "$T/log2" "and none of the source's"
has 'RESULT old-addr-in=\Windows\System32\inetsrv\config\applicationHost.config' "$T/log2" "a web site that is bound to the old address is named; a comment in hosts is not"
has 'also had the address(es) 192.0.2.11 on the source: not set on the new VM, which is on another network' "$T/log" "a further address of the source is named"
printf '192.0.2.11 pub\r\n' > "$R/Windows/System32/drivers/etc/hosts"; chosen "$NEWA"
has 'RESULT old-addr-in=\Windows\System32\drivers\etc\hosts|\Windows\System32\inetsrv' "$T/log2" "what names the further address, which is gone, is named as well"
win chown "$NOJOB"; chosen '{"set":true,"ip":"192.0.2.11","cidr":"192.0.2.0/24","gw":"192.0.2.1","was":"192.0.2.10 192.0.2.11"}'
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.11/24 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53)" "one of its own addresses chosen: it is the first, and none is there twice"
has 'RESULT new-addrs=192.0.2.11=192.0.2.11' "$T/log2" "and said"
win chten "$NOJOB"; chosen '{"set":true,"tenant":true,"ip":"192.0.2.11","cidr":"192.0.2.0/24","gw":"192.0.2.1","was":"192.0.2.10 192.0.2.11"}'
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "the same in a tenant's subnet: it is the card's only one"
has 'RESULT new-addrs=192.0.2.10=192.0.2.11' "$T/log2" "the manager is told what became what"
is "$(grep 'RESULT addrs=' "$T/log2")" "[finalize] RESULT addrs=192.0.2.11" "only the chosen one is looked for before the start"
win chnone "$NOJOB"; mkdir -p "$R/Windows/System32/drivers/etc"; printf '192.0.2.11 pub\r\n' > "$R/Windows/System32/drivers/etc/hosts"; chosen "{$SUBN}"
has 'RESULT old-addr-in=\Windows\System32\drivers\etc\hosts' "$T/log2" "none chosen, and the subnet gives one: what names the old ones is named"; lacks 'new-addrs=' "$T/log2" "and nothing is said to be set"
win ch2 "$NOJOB"; chosen "$(jq -c '.dns = "198.51.100.53 198.51.100.54"' <<<"$NEWA")"
is "$NET_RESULT" "scheduled (Ethernet0: 198.51.100.23/25 gw 198.51.100.1 dns 198.51.100.53,198.51.100.54)" "with DNS servers of the new network"
win ch3 "$NOJOB"; chosen "$NEWA" restore_ip=0
is "$NET_RESULT" "scheduled (card 1: 198.51.100.23/25 gw 198.51.100.1)" "the source's settings are not given back: the chosen address is, and nothing else"
has 'RESULT new-addrs=192.0.2.10=198.51.100.23' "$T/log2" "and said"; has 'RESULT addrs=198.51.100.23' "$T/log2" "and looked for"
has 'WARN: network: no DNS servers are known for the new card 1' "$T/log" "no DNS servers: said"
# The same network, only another address: that is all that changes.
win ch3b "$NOJOB"; chosen '{"set":true,"ip":"192.0.2.30","cidr":"192.0.2.0/24","was":"192.0.2.10 192.0.2.11"}'
is "$NET_RESULT/$WARNINGS" "scheduled (Ethernet0: 192.0.2.30/24 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)/0" "the same network: its further address and its gateway stay, and nothing is named"
has 'RESULT addrs=192.0.2.30 192.0.2.11' "$T/log2" "and both are looked for before the start"
win ch3c "$NOJOB"; chosen '{"set":true,"ip":"192.0.2.30","cidr":"192.0.2.0/24","gw":"192.0.2.254","was":"192.0.2.10 192.0.2.11"}'
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.30/24 192.0.2.11/24 gw 192.0.2.254 dns 192.0.2.53)" "another gateway in it"
win ch4 "$NOJOB"; chosen '{"ip":"198.51.100.23","cidr":"198.51.100.0/25"}' restore_ip=0; is "$NET_SCHEDULED" "" "an address no person chose does not come back that way"
# A domain controller: its own address is its DNS server.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.10,192.0.2.53" "Ethernet0"
win ch5 "$NOJOB"; chosen "$NEWA"
is "$NET_RESULT" "scheduled (Ethernet0: 198.51.100.23/25 gw 198.51.100.1 dns 198.51.100.23,192.0.2.53)" "its own old address as a DNS server becomes the new one"
# A card that asked DHCP, with nothing set on it by hand.
seed; iface "$G1" 1 "" "" "" "" "Ethernet0"; v "$TCPIP\\$G1" "$(sz DhcpIPAddress 192.0.2.10)" "$(sz DhcpSubnetMask 255.255.255.0)"
win ch6 "$NOJOB"; chosen "$(jq -c '.dns = "198.51.100.53"' <<<"$NEWA")"
is "$NET_RESULT/$WARNINGS" "scheduled (Ethernet0: 198.51.100.23/25 gw 198.51.100.1 dns 198.51.100.53)/0" "a card that asked DHCP gets the address as a fixed one"
printf '%s\n' "$NET" | grep -qx 'call :card set1' && ok "and is set, not only looked for" || fail "script: $(printf '%s\n' "$NET" | grep call)"
win ch7 "$NOJOB"; chosen "$(jq -c '.dhcp = true | .tenant = true' <<<"$NEWA")"
is "$NET_RESULT" "dhcp (nothing to restore)" "in a tenant's subnet with DHCP it goes on asking: its network gives it the chosen address"
# Nothing says which configuration was the card's.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "A"; iface "$G2" 0 "10.20.0.5" "255.255.255.0" "" "" "B"
win ch8 '{"machine":{"platform":"vmware","nics":[{"mac":"00:50:56:aa:00:01"},{"mac":"00:50:56:aa:00:02"}]},"options":{}}'; chosen "$(jq -c 'del(.was)' <<<"$NEWA")"
is "$NET_RESULT/$WARNINGS" "scheduled (card 1: 198.51.100.23/25 gw 198.51.100.1)/1" "nothing says which settings were its: it gets the chosen address, and only missing DNS servers are warned of"
has 'RESULT new-addrs=-=198.51.100.23' "$T/log2" "the old address is not known"; has 'RESULT addrs=198.51.100.23' "$T/log2" "none of the old ones is looked for"
win ch9 "$NOJOB"; chosen "{},$NEWA"
has 'WARN: network: the new address was not set (card 2: 198.51.100.23/25, gateway 198.51.100.1): the new VM has only 1 card(s)' "$T/log" "a card the new VM does not have: said"
is "$(grep -c 'RESULT new-addrs=' "$T/log" "$T/log2" | paste -sd ' ')" "$T/log:1 $T/log2:0" "and told once"
# The chosen one is a further address, and the first is of another network: it takes that one's place.
seed; iface "$G1" 0 "203.0.113.5 192.0.2.11" "255.255.255.0 255.255.255.0" "203.0.113.1" "192.0.2.53" "Ethernet0"; v "ControlSet001\\Services\\Tcpip\\Parameters\\PersistentRoutes" '"172.16.0.0,255.240.0.0,203.0.113.254,1"=""'
OWN='{"set":true,"ip":"192.0.2.11","cidr":"192.0.2.0/24","gw":"192.0.2.1","was":"203.0.113.5 192.0.2.11"}'
win ch10 "$NOJOB"; chosen "$OWN"
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "a further address chosen, the first of another network: only the chosen one is set"
has 'RESULT new-addrs=203.0.113.5=192.0.2.11' "$T/log2" "and said"; has 'RESULT addrs=192.0.2.11' "$T/log2" "and looked for"; lacks '203.0.113.5 ' "$T/log2" "and the first is not"
has 'Not in force on it: the routes 172.16.0.0/12' "$T/log" "the route through the old network is named"
# In a tenant's subnet the card has one address, whatever lies in that subnet.
seed; iface "$G1" 0 "192.0.2.10 192.0.2.11 192.0.2.13" "255.255.255.0 255.255.255.0 255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win ch11 "$NOJOB"; chosen "$(jq -c '.tenant = true | .ip = "192.0.2.20" | .was = "192.0.2.10 192.0.2.11 192.0.2.13"' <<<"$OWN")"
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.20/24 gw 192.0.2.1 dns 192.0.2.53)" "a tenant's subnet, a new address: the card's only one"
has "also had the address(es) 192.0.2.11 192.0.2.13 on the source: not set on the new VM, whose card has one address in the tenant's subnet" "$T/log" "and what goes is named"
OPT=(); GUEST_ADDRS=""

# 12. As two real Windows keep it (10 and Server 2025, 2026-12-25): the store of
#     routes, IPv6 addresses, MTU and "skip as source" by the card's LUID, and
#     the card's hardware address.
NSI='ControlSet001\Control\Nsi\{eb004a0'; NSIE='-9b1a-11d4-9123-0050047759bc}'; NS2='ControlSet001\Control\NetworkSetup2\Interfaces'
P1='PCI\VEN_8086&DEV_100E&SUBSYS_11001AF4&REV_03\3&13C0B0C5&0&90'; P2='PCI\VEN_8086&DEV_100E&SUBSYS_11001AF4&REV_03\3&13C0B0C5&0&98'
P3='PCI\VEN_10EC&DEV_8139&SUBSYS_11001AF4&REV_20\3&13C0B0C5&0&90'
BANK=$G1; OFFICE=$G2
# kind GUID N MAC NAME: what Windows 10 keeps of a card besides its settings (LUID 0x8000+N).
kind() {
  v "ControlSet001\\Control\\Class\\$NETC\\000$2" "$(sz NetCfgInstanceId "$1")" "$(dw NetLuidIndex $((0x8000+$2)))" "$(dw '*IfType' 6)"
  v "$NS2\\$1\\Kernel" "$(sz IfAlias "$4")" "\"CurrentAddress\"=hex:$3" "\"PermanentAddress\"=hex:$3"
  v "$NS2\\$1\\Properties\\{a111f1f4-5923-47c0-9a68-d0bafb577901}\\0010" "@=hex(ffff0012):$(utf16hex "$4"),00,00"
}
came() { v "ControlSet001\\Enum\\$1\\Properties\\{83da6326-97a6-4088-9453-a1923f573b29}\\${3:-0066}" "@=hex(ffff0010):$2"; } # DEVICE TIME [0064: when it was installed]
MA='fe,fc,fe,69,4f,58'; MB='fe,fc,fe,d8,55,7e'
SRC='{"machine":{"platform":"scp","nics":[{"name":"net0","mac":"fe:fc:fe:69:4f:58"},{"name":"net1","mac":"FE-FC-FE-D8-55-7E"}]},"options":{}}'
NEWM="02:00:00:00:00:01 02:00:00:00:00:02"
real() { # the two cards of a real Windows 10
  seed
  iface "$BANK" 0 "192.168.84.21 192.168.86.21" "255.255.255.0 255.255.255.0" "" "" "Bank line" "$P2"; kind "$BANK" 2 "$MB" "Bank line"
  iface "$OFFICE" 0 "10.20.0.232" "255.255.255.0" "10.20.0.254" "10.20.0.254 8.8.8.8" "Office" "$P1"; kind "$OFFICE" 1 "$MA" "Office"
  v "${NSI}0$NSIE\\10" "\"0000000280000600c0a8541500000000\"=hex:$B8,10,00,00,00,10,00,00,00,18,ff,80,00" "\"0000000280000600c0a8561500000000\"=hex:$B8,10,00,00,00,10,00,00,00,18,01,00,00"
  v "${NSI}0$NSIE\\16" "\"00000000c63364001800000000000000000000000000000000000002800006000000000280000600c0a8540100000000\"=hex:$B8,ff,ff,ff,ff,05,00,00,00" \
    "\"00000000cb0071001800000000000000000000000000000000000002800006000000000280000600c0a8540100000000\"=hex:$B8,ff,ff,ff,ff,07,00,00,00" \
    "\"00000000c00002001900000000000000000000000000000000000000000000000000000000000000c0a8540100000000\"=hex:$B8,ff,ff,ff,ff,01,00,00,00" \
    "\"000000000000000000000000000000000000000000000000000000018000060000000001800006000a1400fe00000000\"=hex:$B8,ff,ff,ff,ff,01,00,00,00"
  v "${NSI}0$NSIE\\18" '"00000001800006000000000180000600"=hex:dc,05,00,00' '"00000002800006000000000280000600"=hex:78,05,00,00'
  v "${NSI}1$NSIE\\10" "\"000000018000060020010db8000000010000000000000021\"=hex:$B8,10,00,00,00,10,00,00,00,40,01,ff,ff" "\"000000018000060020010db8000000010000000000000521\"=hex:$B8,10,00,00,00,10,00,00,00,40,ff,ff,ff"
  v "${NSI}1$NSIE\\16" "\"0000000020010db800770000000000000000000030000000000000000000000000000000000000000000000180000600000000018000060020010db8000000010000000000000001\"=hex:$B8,ff,ff,ff,ff,ff,ff,ff,ff"
  v 'ControlSet001\Services\Tcpip\Parameters\PersistentRoutes' '"192.0.2.0,255.255.255.128,192.168.84.1,1"=""'
}
bind() { v "ControlSet001\\Services\\$1\\Linkage" "$(ms Bind "${@:2}")"; } # what is ticked: SERVICE \Device\...
real
bind Tcpip "\\Device\\$BANK" "\\Device\\$OFFICE"; bind Tcpip6 "\\Device\\$OFFICE"; bind LanmanServer "\\Device\\Tcpip_$OFFICE"; bind LanmanWorkstation "\\Device\\Tcpip_$BANK" "\\Device\\Tcpip_$OFFICE"
v 'ControlSet001\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules' "$(sz partner-1 "v2.30|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=7777|IF=$BANK|Name=Partner: port|")" "$(sz all-2 'v2.30|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=80|Name=Web|')"
v 'ControlSet001\Services\SharedAccess\Parameters\FirewallPolicy\PublicProfile' "$(sz DisabledInterfaces "$BANK")"
win real10 "$SRC"; wn_build() { echo 19045; }
OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 192.168.84.21/24 192.168.86.21/24 routes 2; Office: 10.20.0.232/24 gw 10.20.0.254 dns 10.20.0.254,8.8.8.8 routes 1)" "two cards known by their hardware addresses, without an agent: both scheduled"
is "$(macs 02-00-00-00-00-02)/$(macs 02-00-00-00-00-01)" "Bank line/Office" "each configuration goes to the card in its card's place"
has "\"Office\" was the source's card 1 (Windows knows it by the card's MAC address): its settings go to the new card 1 (02:00:00:00:00:01)" "$T/log" "and the record says why"
is "$WARNINGS" 0 "nothing is left to do: no warning"
sub() { printf '%s\n' "$NET" | sed -n "/^:$1\$/,/^exit \\/b 0\$/p"; }
have() { sub "$1" | grep -qxF -- "$2" && ok "$3" || fail "$3: $(sub "$1" | head -30)"; } # SUB LINE WHAT
have more1 'netsh interface ipv4 add route prefix=198.51.100.0/24 interface="%NIC%" nexthop=192.168.84.1 metric=5 store=persistent >> "%NLOG%" 2>&1' "a fixed route with its metric"
have more1 'netsh interface ipv4 show route store=persistent 2>nul | findstr /r /c:" 203.0.113.0/24  *%NIX%  *192.168.84.1 *$" /c:" 203.0.113.0/24  *0  *192.168.84.1 *$" >nul 2>&1 || set /a XBAD+=1' "looked for on this card afterwards, or as one of no card (the same route set twice: netsh refuses the second)"
have more1 'netsh interface ipv4 set subinterface "%NIC%" mtu=1400 store=persistent >> "%NLOG%" 2>&1' "the MTU set by hand"
lacks 'mtu=1500' "$NETC_F" "the usual MTU is not set"
have set1 'netsh interface ipv4 add address name="%NIC%" address=192.168.86.21 mask=255.255.255.0 skipassource=true >> "%NLOG%" 2>&1 || call :has 192.168.86.21 || netsh interface ipv4 add address name="%NIC%" address=192.168.86.21 mask=255.255.255.0 >> "%NLOG%" 2>&1 && call :noskip 192.168.86.21 || call :has 192.168.86.21 || set /a SBAD+=1' "an address not used for outgoing traffic stays one"
[ "$(sub noskip | grep -c 'is set without it >> "%NLOG%"')" = 1 ] && ok "a netsh that refuses that says so in the log" || fail "noskip: $(sub noskip)"
have more2 'netsh interface ipv6 add route prefix=2001:db8:77::/48 interface="%NIC%" nexthop=2001:db8:0:1::1 store=persistent >> "%NLOG%" 2>&1' "an IPv6 route"
is "$(sub more2 | grep -c 'ipv6 add address .*2001:db8:0:1::521/64 store=persistent')" 1 "each IPv6 address once"
lacks '0.0.0.0/0' "$NETC_F" "the gateway is not set as a route besides"
lacks '192.0.2.0' "$NETC_F" "a route of no card is in force by itself: not set again"
PS=$(tr -d '\r' < "$FB/hcimig-net.ps1" 2>/dev/null)
is "$(printf '%s\n' "$PS" | grep -E "^(Untick|Rule|Open) " | tr '\n' '/')" "Untick '02-00-00-00-00-02' 'ms_server' 'File and Printer Sharing'/Untick '02-00-00-00-00-02' 'ms_tcpip6' 'IPv6'/Rule 'partner-1' @('02-00-00-00-00-02')/Open 'Public' @('02-00-00-00-00-02')/" "what netsh has no word for goes to PowerShell: two ticks, the rule for this card, the firewall off for it"
[ "$(nline 'call :ps1')" -gt "$(nline 'if defined NIC call :more2')" ] && [ "$(nline 'call :ps1')" -lt "$(nline 'call :name_take' )" ] && [ -n "$(nline 'if %PTRY% GTR 100 goto ps1_late')" ] && ok "after the addresses, before the names, and never waited for without end" || fail "ps1 order"
! printf '%s\n' "$NET" | grep -oE '(goto |call :)[a-z][a-z0-9_]*' | sed -E 's/^(goto |call :)//' | sort -u | while read -r l; do printf '%s\n' "$NET" | grep -qx ":$l" || echo "$l"; done | grep . && ok "every place the script jumps to is there" || fail "a label is missing"
OFF='(before the move)'
is "$(hivexget "$H" "\\ControlSet001\\Control\\Network\\$NETC\\$OFFICE\\Connection" Name | tr -d '\r')/$(hivexget "$H" "\\$NS2\\$OFFICE\\Kernel" IfAlias | tr -d '\r')" "Office $OFF/Office $OFF" "the old card gives its name free in the new VM's registry"
is "$(hivexregedit --export --unsafe-printable-strings "$H" "\\$NS2\\$BANK\\Properties" | tr -d '\r' | grep '^@=')" "@=hex(ffff0012):$(utf16hex "Bank line $OFF"),00,00" "in the third place too"
is "$(printf '%s\n' "$NET" | grep -A1 -x 'set MAC=02-00-00-00-00-0[12]' | sed -n 's/^set WANT=//p' | tr '\n' '/')" "Bank line/Office/" "and the new cards get the names"
WN1=$NET; win_volume_begin; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET" "$WN1" "the same disks adapted once more: the same script"
is "$(hivexget "$H" "\\$NS2\\$OFFICE\\Kernel" IfAlias | tr -d '\r')" "Office $OFF" "and the old card's name does not grow"

# 12b. An adapter of earlier hardware beside the card of today (a server that was
#      moved before): what came last is the card, whatever it has.
real; iface "$G3" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet" "$P3"; kind "$G3" 3 "$MA" "Ethernet"
came "$P1" '00,00,00,00,00,00,d0,01'; came "$P3" '00,00,00,00,00,00,dd,01'
win past "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 192.168.84.21/24 192.168.86.21/24 routes 2)" "a card with DHCP today does not get the fixed address of the adapter before it"
has 'network: "Office" is none of the source'"'"'s cards today' "$T/log" "which is named in the record"
is "$WARNINGS" 0 "without a warning"
came "$P1" '00,00,00,00,00,00,de,01'; win past2 "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$(macs 02-00-00-00-00-01)" "Office" "and the other way round when the fixed one came last"
real; iface "$G3" 0 "10.20.0.99" "255.255.255.0" "" "" "Office 2" "$P3"; kind "$G3" 3 "$MA" "Office 2"
win undated "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT/$WARNINGS" "scheduled (Bank line: 192.168.84.21/24 192.168.86.21/24 routes 2)/2" "two different configurations for one card and no word when each came: both are named, the other card gets its own"

# The lab, 2026-12-26 (Server 2008 R2, an agent in it): a card's type was changed and
# changed back, and the one in between got the same address from DHCP. A Windows before 8
# says only when each was installed, and that is no sign of which one is there today.
seed; iface "$G1" 0 "10.1.0.5 10.3.0.5" "255.255.255.0 255.255.255.0" "10.1.0.1" "10.1.0.53" "Office" "$P1"; iface "$G3" 1 "0.0.0.0" "0.0.0.0" "" "" "Local Area Connection" "$P3"
v "$TCPIP\\$G3" "$(sz DhcpIPAddress 10.1.0.5)" "$(sz DhcpSubnetMask 255.255.255.0)"
came "$P1" '00,00,00,00,00,00,d0,01' 0064; came "$P3" '00,00,00,00,00,00,dd,01' 0064
SWAP='{"machine":{"platform":"windows","nics":[{"name":"Office","mac":"fe:fc:fe:69:4f:58","addrs":["10.1.0.5/24","10.3.0.5/24"]}]},"options":{}}'
win swapped "$SWAP"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_RESULT" "scheduled (Office: 10.1.0.5/24 10.3.0.5/24 gw 10.1.0.1 dns 10.1.0.53)" "of two adapters that had the card's address, the one whose connection the agent saw there"
lacks "none of the source's cards" "$T/log" "which is not called earlier hardware"
win swapped2 "${SWAP/Office/Local Area Connection}"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_SCHEDULED/$WARNINGS" "/0" "and the one with DHCP when that is the connection in use"

# The agent names each card by the id under which Windows keeps its settings (guid):
# nothing is guessed then, whatever the dates say and the connection is called.
D0='00,00,00,00,00,00,d0,01'; D1='00,00,00,00,00,00,dd,01'
pair() { # DATE-OF-OFFICE DATE-OF-THE-OTHER [0066]: the two adapters above
  seed; iface "$G1" 0 "10.1.0.5 10.3.0.5" "255.255.255.0 255.255.255.0" "10.1.0.1" "10.1.0.53" "Office" "$P1"; iface "$G3" 1 "0.0.0.0" "0.0.0.0" "" "" "Local Area Connection" "$P3"
  v "$TCPIP\\$G3" "$(sz DhcpIPAddress 10.1.0.5)" "$(sz DhcpSubnetMask 255.255.255.0)"
  came "$P1" "$1" "${3:-0064}"; came "$P3" "$2" "${3:-0064}"
}
named() { win "named$((NM=${NM:-0}+1))" "$(jq -c --arg g "$1" --arg n "$2" '.machine.nics[0] |= (.guid = $g | .name = $n)' <<<"$SWAP")"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run; } # GUID NAME
FIXED="scheduled (Office: 10.1.0.5/24 10.3.0.5/24 gw 10.1.0.1 dns 10.1.0.53)"
for o in "$D0 $D1" "$D1 $D0"; do
  pair ${o% *} ${o#* }
  named "$G1" "LAN"; is "$NET_RESULT/$WARNINGS" "$FIXED/0" "the adapter that the agent names, with no other sign than the dates (${o##*,00,})"
  has "(its agent names it)" "$T/log" "the record says why"
  named "$G3" "LAN"; is "$NET_SCHEDULED/$WARNINGS" "/0" "and the other one, when it names that"
  named "$G3" "Office"; is "$NET_SCHEDULED/$WARNINGS" "/0" "before the name of the connection"
done
G4='{AB12CD34-5678-90AB-CDEF-0123456789AB}'; o=$G1; G1=$G4; pair "$D0" "$D1"; G1=$o # (one with letters)
for g in "$(tr A-Z a-z <<<"$G4")" "$(tr -d '{}' <<<"$G4")"; do named "$g" "LAN"; is "$NET_RESULT" "$FIXED" "an id written as $g is the same"; done
pair "$D0" "$D1"
named '{99999999-9999-9999-9999-999999999999}' "Office"; is "$NET_RESULT/$WARNINGS" "$FIXED/0" "an id that these disks do not know (a copy from before the card was replaced): as without one"
# Two cards; the agent saw on the second one the address that the first had from DHCP before.
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "10.1.0.53" "Office" "$P1"; v "$TCPIP\\$G1" "$(sz DhcpIPAddress 10.1.0.5)" "$(sz DhcpSubnetMask 255.255.255.0)"; iface "$G2" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "" "Line" "$P2"
win crossed "{\"machine\":{\"platform\":\"windows\",\"nics\":[{\"name\":\"A\",\"mac\":\"00:50:56:aa:00:01\",\"addrs\":[\"169.254.7.7/16\"],\"guid\":\"$G1\"},{\"name\":\"B\",\"mac\":\"00:50:56:aa:00:02\",\"addrs\":[\"10.1.0.5/24\"],\"guid\":\"$G2\"}]},\"options\":{}}"
OPT=(); HCIMIG_LOCAL_MACS=$NEWM run; is "$(macs 02-00-00-00-00-01)/$(macs 02-00-00-00-00-02)" "Office/Line" "before an address that another card had"
# Replaced since the agent looked: another adapter that fits the card came later and is there.
pair "$D0" "$D1" 0066; named "$G1" "Office"; is "$NET_SCHEDULED/$WARNINGS" "/0" "a card that was replaced after the last inventory: the one that came after it"
came "$P3" '00,00,00,00,00,00,de,01' 0067; named "$G1" "LAN"; is "$NET_RESULT/$WARNINGS" "$FIXED/0" "but not one that came later and was taken out again"
pair "$D0" '00,30,ef,7d,00,00,d0,01' 0066; named "$G1" "LAN"; is "$NET_RESULT/$WARNINGS" "$FIXED/0" "nor one that came at the same start of Windows"

# Only the date of the installation is left (a source read through its platform): it is
# taken, and said, because an adapter that was tried and taken out again has the later one.
BYDATE='{"machine":{"platform":"nutanix","nics":[{"name":"1","mac":"50:6b:8d:00:00:01","seen":["10.1.0.5"]}]},"options":{}}'
pair "$D0" "$D1"; win bydate "$BYDATE"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_SCHEDULED/$WARNINGS" "/1" "the one that was installed last, with a warning"
has 'WARN: network: two adapters of this Windows fit the source'"'"'s card 1, and all it says of them is which one was installed last. That one is taken: "Local Area Connection": DHCP (its last address was 10.1.0.5/24). Not taken: "Office": address 10.1.0.5/24 10.3.0.5/24, gateway 10.1.0.1, DNS 10.1.0.53. Look at the IP address of the new VM'"'"'s card 1 after its first start; if it needs the other settings, set them there' "$T/log" "which names both, and what to look at"
pair "$D1" "$D0"; win bydate2 "$BYDATE"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_RESULT/$WARNINGS" "$FIXED/1" "and the other way round"
named "" "LAN"; is "$NET_RESULT/$WARNINGS" "$FIXED/1" "the same with an agent that does not name the cards yet, where the connection has another name by now"
seed; for g in "$G1 $P1" "$G3 $P3"; do iface "${g%% *}" 1 "0.0.0.0" "0.0.0.0" "" "" "LAN ${g:1:1}" "${g#* }"; v "$TCPIP\\${g%% *}" "$(sz DhcpIPAddress 10.1.0.5)" "$(sz DhcpSubnetMask 255.255.255.0)"; done
came "$P1" "$D0" 0064; came "$P3" "$D1" 0064; win bydate3 "$BYDATE"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$WARNINGS" 0 "two that both have only DHCP: it makes no difference, and nobody is asked to look"
seed; for g in "$G1 $P1" "$G3 $P3"; do iface "${g%% *}" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "10.1.0.53" "LAN ${g:1:1}" "${g#* }"; done
came "$P1" "$D0" 0064; came "$P3" "$D1" 0064; win bydate4 "$BYDATE"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_RESULT/$WARNINGS" "scheduled (LAN 3: 10.1.0.5/24 gw 10.1.0.1 dns 10.1.0.53)/0" "nor for an old adapter and its successor with the same settings"
v "$TCPIP\\$G1" "$(dw RegistrationEnabled 0)"; win bydate5 "$BYDATE"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$WARNINGS" 1 "but one where they differ only in what comes besides the addresses"
has 'Not taken: "LAN 1": address 10.1.0.5/24, gateway 10.1.0.1, DNS 10.1.0.53, also: its addresses not registered in DNS. Look' "$T/log" "which it names"

# 12c. A Windows that does not keep the hardware address: the card's place in the VM.
place() { # PNP1 PNP2 SEAT1 SEAT2 [extra]
  seed; iface "$G2" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B" "$2"; iface "$G1" 0 "10.1.0.5" "255.255.255.0" "10.1.0.1" "" "LAN-A" "$1"
  case "$1" in *'&90') at "$1" 'PCI bus 0, device 18, function 0'; at "$2" 'PCI bus 0, device 19, function 0' ;; *'&98') at "$1" 'PCI bus 0, device 19, function 0'; at "$2" 'PCI bus 0, device 18, function 0' ;; esac
  [ -z "${5:-}" ] || { v "ControlSet001\\Enum\\$1" "$(dw UINumber "${5%/*}")"; v "ControlSet001\\Enum\\$2" "$(dw UINumber "${5#*/}")"; }
  win "place$((PN=${PN:-0}+1))" "$(jq -nc --arg a "$3" --arg b "$4" '{machine:{platform:"vmware",nics:[{name:"1",mac:"00:50:56:aa:00:01",seat:$a},{name:"2",mac:"00:50:56:aa:00:02",seat:$b}]},options:{}}')"
  OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
}
ab() { is "$(macs 02-00-00-00-00-01)/$(macs 02-00-00-00-00-02)" "$1" "$2"; }
place "$P1" "$P2" 'pci:0000:00:12.0 8086:100e' 'pci:0000:00:13.0 8086:100e'; ab "LAN-A/LAN-B" "the place on the PCI bus (HCI, SCP)"
place "$P2" "$P1" 'pci:0000:00:12.0 8086:100e' 'pci:0000:00:13.0 8086:100e'; ab "LAN-B/LAN-A" "and the other way round"
place "$P1" "$P2" 'pci:0000:00:12.0 1af4:' 'pci:0000:00:13.0 1af4:'; is "$NET_SCHEDULED/$WARNINGS" "/2" "another kind of card in that place is not taken for it"
V1='PCI\VEN_15AD&DEV_07B0&SUBSYS_07B015AD&REV_01\4&2C0A8A1E&0&00A8'; V2='PCI\VEN_15AD&DEV_07B0&SUBSYS_07B015AD&REV_01\4&1B7E33C0&0&00B0'
place "$V1" "$V2" 'slot:224 15ad:07b0' 'slot:192 15ad:07b0' 192/224; ab "LAN-B/LAN-A" "VMware's slot number"
E1='PCI\VEN_8086&DEV_10D3&SUBSYS_07D015AD&REV_00\005056FFFFAA000100'; E2='PCI\VEN_8086&DEV_10D3&SUBSYS_07D015AD&REV_00\005056FFFFAA000200'
place "$E2" "$E1" 'slot:192 8086:10d3' 'slot:224 8086:10d3' 192/224; ab "LAN-B/LAN-A" "the hardware address in the card's serial number, before its place"
BUS='VMBUS\{F8615163-DF3E-46C5-913F-F2D2F965ED0E}\'
place "$BUS{FE622D97-E3D1-4006-B626-F15D7BECCD7A}" "$BUS{0A622D97-E3D1-4006-B626-F15D7BECCD7B}" 'vmbus:{0a622d97-e3d1-4006-b626-f15d7beccd7b}' 'vmbus:{fe622d97-e3d1-4006-b626-f15d7beccd7a}'; ab "LAN-B/LAN-A" "Hyper-V's id of the card"
seed; iface "$G1" 0 "10.1.0.5" "255.255.255.0" "" "" "LAN-A"; iface "$G2" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B"
win seen '{"machine":{"platform":"nutanix","nics":[{"name":"1","mac":"50:6b:8d:00:00:01","seen":["10.2.0.5"]},{"name":"2","mac":"50:6b:8d:00:00:02","seen":["10.1.0.5","fe80::1"]}]},"options":{}}'
OPT=(); HCIMIG_LOCAL_MACS=$NEWM run; ab "LAN-B/LAN-A" "an address that the platform saw on the card"
win seen1 '{"machine":{"platform":"nutanix","nics":[{"name":"1","mac":"50:6b:8d:00:00:01"},{"name":"2","mac":"50:6b:8d:00:00:02","seen":["10.1.0.5"]}]},"options":{}}'
OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT/$WARNINGS" "scheduled (LAN-A: 10.1.0.5/24)/1" "one card known, the other not: the known one gets its settings"
has 'WARN: network: not given back, set it on the console after the first start: "LAN-B": address 10.2.0.5/16' "$T/log" "and the other is named to type"

# 12d. A card that takes its address from DHCP keeps what else was set on it.
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "10.20.0.53" "Office" "$P1"; kind "$G1" 1 "$MA" "Office"
v "$TCPIP\\$G1" "$(sz DhcpIPAddress 10.20.0.102)" "$(sz DhcpSubnetMask 255.255.255.0)" "$(dw InterfaceMetric 12)" "$(dw TcpAckFrequency 1)" "$(dw TCPNoDelay 1)"
win dhcpdns "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_RESULT" "scheduled (Office: DHCP dns 10.20.0.53)" "DNS servers set by hand on a card with DHCP: given back, no address in the RESULT"
[ -n "$(nline 'call :dcard')" ] && [ -z "$(nline 'call :card set1')" ] && ok "the card keeps DHCP" || fail "dcard: $NET"
have more1 'netsh interface ipv4 set interface interface="%NIC%" metric=12 >> "%NLOG%" 2>&1' "its metric (in force at once: without store=)"
have more1 'if defined NGUID reg add "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" /v TcpAckFrequency /t REG_DWORD /d 1 /f >> "%NLOG%" 2>&1' "a value that a program's guide has people write into the card's key"
[ -n "$(nline 'if %NBAD% EQU 0 if %NXBAD% EQU 0 echo %DATE% %TIME% hcimig: network: RESULT set: %NOK% of 1 card(s) have their settings >> "%NLOG%"')" ] && ok "the script does not call them fixed" || fail "RESULT words"
is "$WARNINGS" 0 "no warning"
# Only the name of such a card, given by a person: that alone, and nothing to report.
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Production" "$P1"; kind "$G1" 1 "$MA" "Production"
win dhcpname "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
is "$NET_RESULT/$NET_SCHEDULED" "dhcp (nothing to restore)/1" "a card with DHCP and a name of its own: the name goes along"
[ -n "$(nline 'set WANT=Production')" ] && ! grep -q 'RESULT' "$NETC_F" && ok "and the script reports no settings" || fail "name only: $NET"
for n in 'Ethernet' 'Ethernet 3' 'Ethernet0' 'Local Area Connection 2'; do
  seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "$n" "$P1"; win "auto${n// /}" "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
  is "$NET_SCHEDULED" "" "Windows' own name \"$n\" is not given back"
done
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "" "" "Site A, line 2" "$P1"; win comma "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run
[ "$NET_SCHEDULED" = 1 ] && ! grep -q 'WANT=' "$NETC_F" && has 'the name of the connection "Site A line 2" has signs that the first-start script cannot hold' "$T/log" "a name with a comma stays Windows' (getmac's list is cut at commas), said in the record"

# 12e. A card that was switched off on the source is switched off again, last of
#      all, and only when another one stays on.
real; v "ControlSet001\\Enum\\$P2" "$(dw ConfigFlags 1)"
win shut "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Office: 10.20.0.232/24 gw 10.20.0.254 dns 10.20.0.254,8.8.8.8 routes 1)" "a switched-off card gets no settings"
has 'network: "Bank line", the source'"'"'s card 2, was switched off in its Windows: the new card 2 (02:00:00:00:00:02) is switched off too' "$T/log" "it is switched off again, and the record names what it had"
[ "$(printf '%s\n' "$NET" | grep -A2 -x 'set MAC=02-00-00-00-00-02' | grep -cx 'call :shut')" = 1 ] && have shut 'netsh interface set interface name="%NIC%" admin=disabled >> "%NLOG%" 2>&1 && echo done > "%FB%\hcimig-net-shut%NN%.ok"' "by netsh, once"
v "ControlSet001\\Enum\\$P1" "$(dw ConfigFlags 1)"; win shutall "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
[ -n "$(nline 'call :card set2')" ] && [ -z "$(nline 'call :shut')" ] && ok "with every card off, none is switched off" || fail "all cards off: $NET_RESULT"

# 12f. Before Windows 8 / Server 2012: no cmdlets for ticks and rules: named.
#      There the names stand in the table of all cards as well.
nm() { printf 'hex:ae,01,84,04,%02x,00,%s' $((${#1}*2)) "$(utf16hex "$1")"; for ((i=${#1}; i<1153; i++)); do printf ',00,00'; done; }
real; bind Tcpip "\\Device\\$BANK" "\\Device\\$OFFICE"; bind LanmanServer "\\Device\\Tcpip_$OFFICE"; bind LanmanWorkstation "\\Device\\Tcpip_$BANK" "\\Device\\Tcpip_$OFFICE"; bind Tcpip6 "\\Device\\$BANK" "\\Device\\$OFFICE"
v 'ControlSet001\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules' "$(sz partner-1 "v2.10|Action=Allow|Active=TRUE|Dir=In|IF=$BANK|Name=Partner|")"
v 'ControlSet001\Control\Nsi\{eb004a11-9b1a-11d4-9123-0050047759bc}\10' "\"0000000180000600\"=$(nm Office)" "\"0000000280000600\"=$(nm 'Bank line')" "\"0000000780000600\"=$(nm 'Office 2')"
win r2 "$SRC"; wn_build() { echo 7601; }; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
[ ! -e "$FB/hcimig-net.ps1" ] && has 'WARN: network: given back on "Bank line" except: no tick at File and Printer Sharing on this card: take it away on the new one too' "$T/log" "Server 2008 R2: the tick is named to take away"
has 'firewall rule(s) for this card: Partner: choose the new card there' "$T/log" "and the rule for this card"
all() { hivexregedit --export --unsafe-printable-strings "$H" '\ControlSet001\Control\Nsi\{eb004a11-9b1a-11d4-9123-0050047759bc}\10' | tr -d '\r' | sed -n "s/^\"$1\"=hex(3)://p"; }
x=$(all 0000000180000600); is "$(printf '%s' "$x" | tr ',' '\n' | wc -l | tr -d ' ')/${x:0:$((18+24*6))}" "$((6+2306-1))/ae,01,84,04,30,00,$(utf16hex "Office $OFF")," "the table's name is changed in place, its length too, and the value keeps its size"
case "$(all 0000000780000600)" in "ae,01,84,04,10,00,$(utf16hex 'Office 2'),00,"*) ok "a card with a longer name is not touched" ;; *) fail "Office 2 was changed" ;; esac
eval "$(sed -n '/^wn_build() {/,/^}/p' "$FIN")"

# 12g. The new VM's card is on another network: routes stay when their next hop is there.
real; iface "$BANK" 0 "192.168.84.21" "255.255.255.0" "192.168.84.254" "" "Bank line" "$P2"
win newnet "$SRC"; OPT=([card_addrs]='[{"cidr":"10.20.0.0/24","gw":"10.20.0.254"},{"ip":"203.0.113.77","cidr":"203.0.113.0/24","gw":"203.0.113.1"}]'); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 203.0.113.77/24 gw 203.0.113.1; Office: 10.20.0.232/24 gw 10.20.0.254 dns 10.20.0.254,8.8.8.8 routes 1)" "a new address: without the old routes; the other card keeps its own"
has 'WARN: network: the new card 2 is on another network (203.0.113.0/24) than "Bank line" was. Not in force on it: the routes 198.51.100.0/24 via 192.168.84.1 metric 5, 203.0.113.0/24 via 192.168.84.1 metric 7, 192.0.2.0/25 via 192.168.84.1' "$T/log" "they are named, with the one of no card"
lacks 'nexthop=192.168.84.1' "$NETC_F" "and not set"
real; win samenet "$SRC"; OPT=([card_addrs]='[{},{"set":true,"ip":"192.168.84.77","cidr":"192.168.84.0/24","was":"192.168.84.21 192.168.86.21"}]'); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 192.168.84.77/24 192.168.86.21/24 routes 2; Office: 10.20.0.232/24 gw 10.20.0.254 dns 10.20.0.254,8.8.8.8 routes 1)" "another address in the same network: the card keeps its routes and its address in a second one"
lacks 'on another network' "$T/log" "and nothing is said to be lost"
# A tenant's subnets give every card a gateway. The machine keeps one default gateway, at the card that
# had it: with two its answers leave by the wrong card. (The second new card is the first in the registry.)
bank() { real; iface "$BANK" 0 "192.168.84.21" "255.255.255.0" "$1" "" "Bank line" "$P2"; iface "$OFFICE" 0 "10.20.0.232" "255.255.255.0" "$2" "" "Office" "$P1"; } # its gateway, and that of the office card
ways() { OPT=([card_addrs]="[{\"set\":true,\"tenant\":true,\"ip\":\"${3:-10.20.0.232}\",\"cidr\":\"${3:-10.20.0.0}/24\",\"gw\":\"$1\",\"was\":\"10.20.0.232\"},{\"set\":true,\"tenant\":true,\"ip\":\"198.51.100.9\",\"cidr\":\"198.51.100.0/24\",\"gw\":\"$2\",\"was\":\"192.168.84.21\"}]"); HCIMIG_LOCAL_MACS=$NEWM run; printf '%s' "$NET_RESULT" | grep -oE '(Bank line|Office): [^;)]*' | sed 's/ dns.*//; s/ routes.*//' | paste -sd ';' -; } # the gateways given [ADDRESS of the office card]
bank "" 10.20.0.254; win way1 "$SRC"
is "$(ways 10.20.0.1 198.51.100.1)" "Bank line: 198.51.100.9/24;Office: 10.20.0.232/24 gw 10.20.0.1" "two cards in a tenant's subnets: the one without a default gateway gets none"
has '198.51.100.9/24, no default gateway (198.51.100.1): the machine has one already' "$T/log" "and that is said"
bank 192.168.84.254 ""; win way2 "$SRC"; is "$(ways 10.20.0.1 198.51.100.1)" "Bank line: 198.51.100.9/24 gw 198.51.100.1;Office: 10.20.0.232/24" "the same where the second card has it"
bank 192.168.84.254 10.20.0.254; win way3 "$SRC"; is "$(ways 10.20.0.1 198.51.100.1)" "Bank line: 198.51.100.9/24 gw 198.51.100.1;Office: 10.20.0.232/24 gw 10.20.0.1" "both had one: both get one"
bank "" ""; win way4 "$SRC"; is "$(ways 10.20.0.1 198.51.100.1)" "Bank line: 198.51.100.9/24;Office: 10.20.0.232/24 gw 10.20.0.1" "none had one: the first card gets it"
bank "" 10.20.0.254; win way5 "$SRC"; is "$(ways "" 198.51.100.1)" "Bank line: 198.51.100.9/24;Office: 10.20.0.232/24 gw 10.20.0.254" "none is given for the card that had one, and its network is the same: it keeps its own"
bank "" 10.20.0.254; win way6 "$SRC"; is "$(ways "" 198.51.100.1 203.0.113.9)" "Bank line: 198.51.100.9/24 gw 198.51.100.1;Office: 203.0.113.9/24" "in another network that one is gone: the other card gets the machine's only one"
# The office card asks DHCP, as on the source: it has the default gateway from there, which only the source can say.
bank "" ""; iface "$OFFICE" 1 "0.0.0.0" "0.0.0.0" "" "" "Office" "$P1"
said() { jq -c --argjson m "$1" '.machine.nics[0] += {"addrs": ["10.20.0.232/24"], "gateway": "10.20.0.254"} | .machine += $m' <<<"$SRC"; }
BANKN='[{},{"set":true,"ip":"198.51.100.9","cidr":"198.51.100.0/24","gw":"198.51.100.1","was":"192.168.84.21"}]'
win way7 "$(said '{}')"; OPT=([card_addrs]=$BANKN); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 198.51.100.9/24; Office: DHCP routes 2)" "the other card has it from DHCP, by the source's word: no second one"
win way8 "$(said '{"boot_image": true}')"; OPT=([card_addrs]=$BANKN); HCIMIG_LOCAL_MACS=$NEWM run
is "$NET_RESULT" "scheduled (Bank line: 198.51.100.9/24 gw 198.51.100.1; Office: DHCP routes 2)" "what the hcimig image got from DHCP on the source says nothing of this system"

# A machine with ONE card, and no sign which of its adapters that is (a Windows
# before 10, a platform that says no place): the one Windows saw last, not the one
# with the fixed address.
one() { win "$1" '{"machine":{"platform":"nutanix","nics":[{"name":"nic0","mac":"50:6b:8d:00:00:01"}]},"options":{}}'; OPT=(); HCIMIG_LOCAL_MACS="02:00:00:00:00:01" run; }
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Old" "$P1"; iface "$G2" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet 2" "$P3"
one lone1; is "$NET_RESULT" "scheduled (Old: 192.0.2.10/24 gw 192.0.2.1)" "one card, one fixed configuration and no word when each adapter came: it is given back"
came "$P1" '00,00,00,00,00,00,d0,01'; came "$P3" '00,00,00,00,00,00,dd,01'
one lone2; is "$NET_RESULT/$WARNINGS" "dhcp (nothing to restore)/0" "the adapter it saw last has DHCP: the older one's fixed address, perhaps in use elsewhere by now, is not given to the new card"
has 'network: "Old" is none of the source'"'"'s cards today' "$T/log" "and is named in the record"
iface "$G2" 0 "192.0.2.77" "255.255.255.0" "192.0.2.1" "" "Now" "$P3"
one lone3; is "$NET_RESULT/$WARNINGS" "scheduled (Now: 192.0.2.77/24 gw 192.0.2.1)/0" "two different fixed ones: the last one, where it used to be left to a person"
iface "$G2" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Now" "$P3"
one lone4; is "$NET_RESULT" "scheduled (Now: 192.0.2.10/24 gw 192.0.2.1)" "an adapter that was replaced and kept its address: the present one"
has '"Old" has the same settings as "Now" (an adapter of earlier hardware): counted once' "$T/log" "and the old one is not called lost"

# Every address of a card marked "skip as source": netsh cannot mark the first.
real; v "${NSI}0$NSIE\\10" "\"0000000280000600c0a8541500000000\"=hex:$B8,10,00,00,00,10,00,00,00,18,01,80,00" "\"0000000280000600c0a8561500000000\"=hex:$B8,10,00,00,00,10,00,00,00,18,01,00,00"
wn_build() { echo 19045; }
win aside "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
grep -q "^Skip '02-00-00-00-00-02' '192.168.84.21'" "$FB/hcimig-net.ps1" && [ -n "$(nline 'call :ps1')" ] && ok "all addresses of a card not for outgoing traffic: PowerShell marks the first" || fail "Skip: $(cat "$FB/hcimig-net.ps1" 2>&1 | tail -5)"
wn_build() { echo 7601; }; win aside7 "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
has '192.168.84.21 was not used for outgoing traffic (skip as source), like every address of this card' "$T/log" "before Windows 8 it is named, with the command"
eval "$(sed -n '/^wn_build() {/,/^}/p' "$FIN")"

# 12h. Large frames are noted, not set.
real; v "${NSI}0$NSIE\\18" '"00000002800006000000000280000600"=hex:28,23,00,00'
win jumbo "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
lacks 'mtu=' "$NETC_F" "an MTU of 9000 is not set"; has 'a card had an MTU of 9000 (large frames)' "$T/log" "it is noted"

# 12i. Network Load Balancing: the new card is not in the set of servers that shares an
# address, so it gets the server's own address only.
nlb() { # ADDRESSES MASKS SHARED OWN [ALL THAT ARE SHARED]
  seed; iface "$G1" 0 "$1" "$2" "192.0.2.1" "192.0.2.53" "Ethernet0"; v "ControlSet001\\Services\\WLBS\\Parameters\\Interface\\$G1" "$(sz ClusterIPAddress "$3")" "$(sz DedicatedIPAddress "$4")" "$(sz ClusterName web)" ${5:+"$(ms VirtualIPAddresses $5)"}
  win nlb "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
}
M=255.255.255.0
nlb "192.0.2.10 192.0.2.50 192.0.2.51" "$M $M $M" 192.0.2.50 192.0.2.10
is "$NET_RESULT/$WARNINGS" "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53)/0" "load balancing: the server's own address is given back, the shared ones are not"
has 'network: not given back on "Ethernet0": 192.0.2.50 192.0.2.51, which the servers of its Network Load Balancing cluster share' "$T/log" "they are named in the record"
nlb "192.0.2.50 192.0.2.10" "$M $M" 192.0.2.50 0.0.0.0
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53)" "it does not say which one is its own: the shared one that it names is left out"
nlb "192.0.2.10 192.0.2.11 192.0.2.50 192.0.2.51" "$M $M $M $M" 192.0.2.50 "" "192.0.2.50 192.0.2.51"
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "since Windows Server 2008 the shared ones are listed: each of its own is given back"
has 'network: not given back on "Ethernet0": 192.0.2.50 192.0.2.51, which' "$T/log" "and both that are shared are named"
nlb "192.0.2.50" "$M" 192.0.2.50 0.0.0.0
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.50/24 gw 192.0.2.1 dns 192.0.2.53)" "a card with no address of its own keeps what it has"
nlb "192.0.2.10 192.0.2.11" "$M $M" 192.0.2.50 192.0.2.10
is "$NET_RESULT" "scheduled (Ethernet0: 192.0.2.10/24 192.0.2.11/24 gw 192.0.2.1 dns 192.0.2.53)" "settings of a set it has left: nothing is taken away"

# The services that hcimig stopped on the source before the final copy are
# started as soon as the network is set, in the order given.
rline() { printf '%s\n' "$RUNS" | grep -n -F -- "$1" | head -1 | cut -d: -f1; }
SL='>> "%SystemRoot%\Temp\hcimig-services.log" 2>&1'
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win svcs "$NOJOB"
OPT=([start_services]='MSSQL$ERP SQLAgent$ERP bad&calc a"b %PATH%'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ -n "$(rline 'sc start "SQLAgent$ERP"')" ] && [ "$(rline 'call "%FB%\hcimig-net.cmd"')" -lt "$(rline 'sc start "MSSQL$ERP"'" $SL")" ] && [ "$(rline 'sc start "MSSQL$ERP"')" -lt "$(rline 'sc start "SQLAgent$ERP"')" ] && [ "$(rline 'sc start "SQLAgent$ERP"')" -lt "$(rline ':remove')" ] && ok "stopped services: started after the network part, the first of them first" || fail "stopped services: $RUNS"
[ "$(printf '%s\n' "$RUNS" | grep -c '^sc start ')" = 2 ] && ! printf '%s\n' "$RUNS" | grep -q 'calc\|PATH%' && ok "a name that is no service's name never reaches the script" || fail "names: $RUNS"
has 'as soon as the network is set: MSSQL$ERP; SQLAgent$ERP' "$T/log" "the record names them"
[ "$(grep -c $'\r$' "$RUNC_F")" = "$(wc -l < "$RUNC_F")" ] && ok "the script keeps its Windows line ends" || fail "Unix line ends"
# A name with a blank, a bracket or a #: the agent gives them all by a second option.
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
win svcnamed "$NOJOB"
OPT=([start_services]='MSSQL$MICROSOFT##WID' [start_services_named]='Lotus Domino Server (DDominoData);MSSQL$MICROSOFT##WID;Start & calc;a"b c;%PATH% x'); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ "$(rline 'sc start "Lotus Domino Server (DDominoData)" '"$SL")" -lt "$(rline 'sc start "MSSQL$MICROSOFT##WID" '"$SL")" ] && ok "a name with blanks: started too, in the order given" || fail "names with blanks: $RUNS"
[ "$(printf '%s\n' "$RUNS" | grep -c '^sc start ')" = 2 ] && ! printf '%s\n' "$RUNS" | grep -q 'calc\|PATH% x' && ok "and none that is no service's name" || fail "names: $RUNS"
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet0"
win svconly "$NOJOB"
OPT=([start_services]=MSSQLSERVER [guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$FIRSTBOOT_PLACED" 1 "nothing else to do at the first start: the services alone place the script"
[ -n "$(rline 'sc start "MSSQLSERVER"')" ] && has 'set LOG=%SystemRoot%\Temp\hcimig-services.log' "$RUNC_F" "its log is the services' log"
# A node of a failover cluster: what the cluster starts is left to it.
v 'ControlSet001\Services\ClusSvc' "$(dw Start 2)"; v 'ControlSet001\Services\MSSQLSERVER' "$(dw Start 3)"; v 'ControlSet001\Services\AppSvc' "$(dw Start 2)"
win svcclus "$NOJOB"
OPT=([start_services]="MSSQLSERVER AppSvc" [guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ -n "$(rline 'sc start "AppSvc"')" ] && [ -z "$(rline 'sc start "MSSQLSERVER"')" ] && ok "a cluster node: its manual services are left to the cluster" || fail "cluster: $RUNS"
win svcnone "$NOJOB"
OPT=([guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$FIRSTBOOT_PLACED" "" "no service was stopped: nothing is placed for it"

# The service DHCP Client. netsh sets a card's IPv4 address and its DNS servers through it, and
# has only "The interface is unknown." or "The RPC server is unavailable." where it does not run:
# a Server 2008 R2 stayed without its addresses at two starts (2026-12-26; a program had switched
# the service off at the first one). A server with fixed addresses may have it off for good.
part() { printf '%s\n' "$NET" | sed -n "/^:$1\$/,/^exit \\/b 0\$/p"; }
dhcpsvc() {
  seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"
  [ -z "$2" ] || v 'ControlSet001\Services\Dhcp' "$(dw Start "$2")"
  win "$1" "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
}
dhcpsvc dhcpauto 2
for i in card dcard; do
  [ "$(part $i | grep -A1 -x 'if not defined NIC goto card_none' | tail -1)" = 'call :dhcpon' ] && ok "$i: as soon as the card is there the script sees to it that DHCP Client runs" || fail "$i: no look at DHCP Client: $(part $i)"
done
[ "$(part card | grep -B1 -x 'call :%1' | grep -cx 'call :dhcpon')" = 1 ] && [ "$(part card | grep -x 'call :%1\|call :dhcpon' | tail -2 | head -1)" = 'call :dhcpon' ] && ok "and once more before the second set: a program may have switched it off in between" || fail "the second set: $(part card)"
is "$(part dhcpon | grep -v '^echo ')" ':dhcpon
if not exist "%SystemRoot%\System32\sc.exe" exit /b 0
sc query Dhcp 2>nul | find ": 4 " >nul && exit /b 0
sc config Dhcp start= auto >> "%NLOG%" 2>&1
net start Dhcp >> "%NLOG%" 2>&1
exit /b 0' "one that runs is left alone; one that does not is started, and how it starts is as on the source"
[ "$(part dhcpon | grep '^echo ' | grep -c 'DHCP Client does not run.*>> "%NLOG%"$')" = 1 ] && ok "and the script's log says so" || fail "dhcpon says nothing: $(part dhcpon)"
! printf '%s\n' "$NET" | grep -q 'dhcpoff\|start= disabled' && ok "a source where it runs: nothing is switched off" || fail "switched off although it runs on the source"
lacks 'DHCP Client' "$T/log" "and the record has nothing about it"
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet0"; v 'ControlSet001\Services\Dhcp' "$(dw Start 4)"
win dhcpnone "$NOJOB"; OPT=([guest_tools]=0); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
lacks 'DHCP Client' "$T/log" "no card gets anything: the service is left alone"
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Site A"; v 'ControlSet001\Services\Dhcp' "$(dw Start 4)"
win dhcpname "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ "$NET_SCHEDULED" = 1 ] && ! printf '%s\n' "$NET" | grep -q 'call :dhcpoff' && lacks 'DHCP Client' "$T/log" "nor when a card gets only its name back: netsh does that without it" || fail "only a name: $NET_SCHEDULED $NET"
dhcpsvc dhcphand 3
[ -n "$(nline 'sc config Dhcp start= demand >> "%NLOG%" 2>&1')" ] && ! printf '%s\n' "$NET" | grep -q 'dhcpoff\|start= auto' && ok "one that is started by hand stays so" || fail "Start 3: $(part dhcpon)"
dhcpsvc dhcpoff 4
[ -n "$(nline 'sc config Dhcp start= demand >> "%NLOG%" 2>&1')" ] && ok "switched off on the source: it runs while the cards get their settings" || fail "Start 4: $(part dhcpon)"
is "$(part dhcpoff | cut -d'>' -f1 | sed 's/ *$//')" ':dhcpoff
if not exist "%SystemRoot%\System32\sc.exe" exit /b 0
sc config Dhcp start= disabled
sc stop Dhcp
exit /b 0' "and is switched off again"
[ "$(part dhcpoff | grep -c '^sc config Dhcp start= disabled .*&& echo .*switched off again.*|| echo .*by hand')" = 1 ] && ok "with a line in the script's log, also when Windows refuses that" || fail "dhcpoff: $(part dhcpoff)"
[ "$(printf '%s\n' "$NET" | grep -n '^call :card\|^if defined NIC call :more\|^call :ps1$' | tail -1 | cut -d: -f1)" -lt "$(nline 'call :dhcpoff')" ] && [ "$(nline 'call :dhcpoff')" -lt "$(printf '%s\n' "$NET" | grep -n 'RESULT' | head -1 | cut -d: -f1)" ] && ok "after the last card, before the result" || fail "place of dhcpoff"
has 'the Windows service DHCP Client is switched off on this machine' "$T/log" "the record names it"
is "$WARNINGS" 0 "without a warning: nobody has to do anything"
[ "$(grep -c $'\r$' "$NETC_F")" = "$(wc -l < "$NETC_F")" ] && ok "with Windows line ends" || fail "Unix line ends"
# The platform's own guest tools switch the service off while they are at work at a start on another
# VM. One that was powered off just then, and is started from its last copy once more (the lab,
# 2026-12-27, Server 2025), had it off for good: its card with DHCP had no address any more.
# cutoff NUMBER: a first start that was cut off has left the service at that start type
cutoff() {
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\ControlSet001\\Services\\Dhcp]\r\n%s\r\n\r\n' "$S" "$(dw Start "$1")" > "$T/cut.reg"
  hivexregedit --merge --prefix "$S" "$H" "$T/cut.reg" || fail "the cut-off start is not made"
  WN1=$NET; win_volume_begin; hive_session; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
}
dhcpstart() { printf '%d' "$(hivexget "$H" '\ControlSet001\Services\Dhcp' Start 2>/dev/null | tr -d '\r' | sed 's/^dword:/0x/')"; }
dhcpsvc dhcpcut 2
is "$(svc WasDhcpStart)" 2 "how it starts on the source is kept for a first start that is cut off"
cutoff 4
is "$NET" "$WN1" "cut off while a program had it switched off: the same script as before"
is "$(dhcpstart)/$(svc WasDhcpStart)" 2/2 "and it starts by itself again, as on the source"
has 'left the Windows service DHCP Client at "disabled": it is "automatic" again, as on the source' "$T/log" "the record says so"
lacks 'is switched off on this machine' "$T/log" "and does not take it for the source's"
is "$WARNINGS" 0 "without a warning: nobody has to do anything"
dhcpsvc dhcpcut4 4; cutoff 3
is "$NET" "$WN1" "off on the source, and cut off while hcimig's script had it running: the same script as before"
is "$(dhcpstart)/$(svc WasDhcpStart)" 4/4 "and it is off again, as on the source"
seed; iface "$G1" 1 "0.0.0.0" "0.0.0.0" "" "" "Ethernet0"; v 'ControlSet001\Services\Dhcp' "$(dw Start 2)"
win dhcponly "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ "$FIRSTBOOT_PLACED" = 1 ] && ok "a Windows with DHCP only has a first start of its own" || fail "no first start placed"
cutoff 4
is "$(dhcpstart)" 2 "a Windows with DHCP only, which gets no settings: the service is given back there too"


# Several cards. While Windows installs a card it has read what the others are set to, and writes
# that back at the end: a card that gets its settings in between has no DNS servers then and asks
# for another address at the next start, and netsh reported no error (a Server 2008 R2,
# 2026-12-26). So nothing is set before Windows lists every card of the new VM.
all_two() { seed; iface "$G1" 0 "10.2.0.5" "255.255.0.0" "" "" "LAN-B"; iface "$G2" "$2" "10.1.0.5" "255.255.255.0" "10.1.0.1" "10.1.0.53" "LAN-A"; win "$1" "$AGENT"; OPT=(); HCIMIG_LOCAL_MACS=$3 run; }
all_two alltwo 0 "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
is "$(printf '%s\n' "$NET" | grep -c '^set MACS=')/$(printf '%s\n' "$NET" | grep '^set MACS=')" "1/set MACS=FE-FC-FE-00-00-01 FE-FC-FE-00-00-02" "two cards: the script knows both, as getmac writes them"
[ "$(nline 'set MACS=FE-FC-FE-00-00-01 FE-FC-FE-00-00-02')" -lt "$(printf '%s\n' "$NET" | grep -n '^call :' | head -1 | cut -d: -f1)" ] && [ -n "$(nline 'set NALL=')" ] && ok "before it looks for the first" || fail "MACS comes late: $NET"
for i in card dcard; do
  is "$(part $i | sed -n '2,5p')" 'call :find
if not defined NIC goto card_none
call :all
call :dhcpon' "$i: the card is found, then all are waited for, and only then something is set"
done
is "$(part all | grep -v 'echo ')" ':all
if defined NALL exit /b 0
set NALL=1
if defined NAGAIN exit /b 0
set NTRY=0
:all_look
set LATE=
getmac /v /fo csv /nh > "%FB%\hcimig-net-cards.txt" 2>nul
for %%m in (%MACS%) do find /i "%%m" "%FB%\hcimig-net-cards.txt" >nul || set LATE=%%m
if not defined LATE exit /b 0
set /a NTRY+=1
if %NTRY% LSS 36 ping -n 6 127.0.0.1 >nul
if %NTRY% LSS 36 goto all_look
exit /b 0' "once, a look every five seconds, three minutes at most: a card that never comes keeps the others waiting no longer; not again after the platform's tools"
[ "$(part all | grep -c 'echo %DATE% %TIME% hcimig: network: .*%LATE%.*>> "%NLOG%"$')" = 2 ] && ok "the log says that it waits and for which card, and that it goes on without it" || fail "the wait says nothing"
[ "$(part card_none | sed -n 2p)" = 'set NALL=1' ] && ok "nor where a card was looked for in vain for ten minutes already" || fail "card_none: $(part card_none)"
all_two allone 1 "fe:fc:fe:00:00:01 fe:fc:fe:00:00:02"
[ -n "$(nline 'set MACS=FE-FC-FE-00-00-01 FE-FC-FE-00-00-02')" ] && ok "a card with DHCP is waited for too: nothing else looks for it" || fail "the card with DHCP is not in the list: $NET"
real; v "ControlSet001\\Enum\\$P2" "$(dw ConfigFlags 1)"; win allshut "$SRC"; OPT=(); HCIMIG_LOCAL_MACS="$NEWM 02:00:00:00:00:03" run
[ -n "$(nline 'set MACS=02-00-00-00-00-01 02-00-00-00-00-03')" ] && ok "one that is switched off again is not: Windows lists it without its address then" || fail "shut card: $(printf '%s\n' "$NET" | grep MACS)"
win allshut2 "$SRC"; OPT=(); HCIMIG_LOCAL_MACS=$NEWM run
[ -n "$(nline 'call :shut')" ] && ! printf '%s\n' "$NET" | grep -q 'MACS\|:all' && ok "with only one left there is nothing to wait for" || fail "a wait for one card: $NET"
seed; iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "192.0.2.53" "Ethernet0"; win allsingle "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
[ "$NET_SCHEDULED" = 1 ] && ! printf '%s\n' "$NET" | grep -q 'MACS\|:all' && ok "nor on a new VM with one card" || fail "a wait on a VM with one card: $NET"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
