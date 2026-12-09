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
for b in nics winvirtio guesttools winnet; do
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
G1='{11111111-1111-1111-1111-111111111111}'; G2='{22222222-2222-2222-2222-222222222222}'; G3='{33333333-3333-3333-3333-333333333333}'

# win NAME: a Windows volume with the seeded SYSTEM hive; JOB with $2.
win() {
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/Windows/System32/config" "$R/Windows/Temp"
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
S1='netsh interface ipv4 set address name="%NIC%" source=static address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 >> "%NLOG%" 2>&1'
D1='netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 >> "%NLOG%" 2>&1'
D2='netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 >> "%NLOG%" 2>&1'
[ -n "$(nline ':set1')" ] && [ "$(nline ':set1')" -lt "$(nline "$S1")" ] && [ "$(nline "$S1")" -lt "$(nline "$D1")" ] && [ "$(nline "$D1")" -lt "$(nline "$D2")" ] && ok "netsh: address, mask and gateway, then the DNS servers in their order (without validate= on old Windows)" || fail "netsh lines: $NET"
[ "$(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p' | grep -c '^netsh ')" = 3 ] && ok "nothing else is changed on the card" || fail "set1: $(printf '%s\n' "$NET" | sed -n '/^:set1$/,/^exit \/b 0$/p')"
! printf '%s\n' "$NET" | grep -q -i 'wmic\|powershell' && ok "no wmic, no PowerShell" || fail "uses wmic or PowerShell"
printf '%s\n' "$NET" | grep -qxF "for /f \"tokens=1 delims=,\" %%a in ('getmac /v /fo csv /nh 2^>nul ^| find /i \"%MAC%\"') do set NIC=%%~a" && ok "the adapter's name comes from getmac by MAC address" || fail "getmac line: $(printf '%s\n' "$NET" | grep getmac)"
printf '%s\n' "$NET" | grep -qx 'if %TRY% GEQ 60 exit /b 1' && printf '%s\n' "$NET" | grep -qx 'ping -n 11 127.0.0.1 >nul' && ok "it waits for the card up to 60 times 10 seconds" || fail "no bounded wait for the card"
[ "$(nline 'call :has %IP1%')" -lt "$(nline 'if not errorlevel 1 goto card_have')" ] && [ "$(nline 'if not errorlevel 1 goto card_have')" -lt "$(nline 'call :%1')" ] && ok "a card that already has the address is left alone" || fail "no check before changing"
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
CALLN='if exist "%FB%\hcimig-net.cmd" call "%FB%\hcimig-net.cmd"'
[ -n "$(RN "$CALLN")" ] && [ "$(RN "$CALLN")" -lt "$(RN 'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"')" ] && [ "$(RN 'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"')" -lt "$(RN 'cd /d "%SystemRoot%\Temp\hcimig-vmtools"')" ] && [ "$(RN 'cd /d "%SystemRoot%\Temp\hcimig-vmtools"')" -lt "$(RN 'VMOptimizationTools.exe /quiet >> "%LOG%" 2>&1')" ] && ok "one script: the network settings first, then the tools" || fail "order: $RUNS"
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
has 'WARN: network: NOT given back, type it on the console after the first start: "LAN-A": address 10.1.0.5/24, gateway 10.1.0.1, DNS 10.1.0.53' "$T/log" "the record names the first configuration to type"
has 'WARN: network: NOT given back, type it on the console after the first start: "LAN-B": address 10.2.0.5/16, gateway none, DNS none' "$T/log" "and the second"
has '##hcimig step=network status=skip msg=fixed IP settings NOT given back' "$T/log" "the step ends as not done, with the reason"
[ ! -e "$NETC_F" ] && ok "no network script" || fail "network script placed although the cards cannot be told apart"
# One card but two different configurations: the same answer.
win oneblind "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "not-restored (this VM has one network card and the system has 2 different"*) ok "one card, two different configurations: not guessed" ;; *) fail "RESULT: $NET_RESULT" ;; esac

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
netsh interface ipv4 set address name="%NIC%" source=static address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 >> "%NLOG%" 2>&1
netsh interface ipv4 add address name="%NIC%" address=192.0.2.11 mask=255.255.255.0 >> "%NLOG%" 2>&1
netsh interface ipv4 add address name="%NIC%" address=198.51.100.7 mask=255.255.255.128 >> "%NLOG%" 2>&1
netsh interface ipv4 add route prefix=0.0.0.0/0 interface="%NIC%" nexthop=192.0.2.2 >> "%NLOG%" 2>&1
netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 set dnsservers name="%NIC%" source=static address=192.0.2.53 >> "%NLOG%" 2>&1
netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.54 index=2 >> "%NLOG%" 2>&1
netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.55 index=3 validate=no >> "%NLOG%" 2>&1 || netsh interface ipv4 add dnsservers name="%NIC%" address=192.0.2.55 index=3 >> "%NLOG%" 2>&1
exit /b 0'
[ "$SET1" = "$EXP" ] && ok "netsh: first address with the first gateway, the other addresses, the second gateway as a default route, the DNS servers in order" || fail "set1 was:
$SET1"
is "$(printf '%s\n' "$NET" | grep -c '^call :card ')" 1 "one card is set, once"

# 6. What is not given back is named: WINS, DNS suffix, VLAN id; a team
#    adapter is not a card. Metrics set by hand go with the settings (seen
#    on the lab: a Windows 7 set up with netsh has gateway metric 1).
seed
iface "$G1" 0 "192.0.2.10" "255.255.255.0" "192.0.2.1" "" "Ethernet0"
v "$TCPIP\\$G1" "$(dw InterfaceMetric 15)" "$(sz Domain corp.example)" "$(ms DefaultGatewayMetric 5)"
v "ControlSet001\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$G1" "$(ms NameServerList 192.0.2.40)"
v "ControlSet001\\Control\\Class\\$NETC\\0007" "$(sz NetCfgInstanceId "$G1")" "$(sz VlanID 30)"
v "ControlSet001\\Control\\Class\\$NETC\\0008" "$(sz NetCfgInstanceId "$G3")"
iface "$G2" 0 "10.9.9.9" "255.255.255.0" "" "" "Team1" 'COMPOSITEBUS\MS_IMPLAT_MP\5&1'
win notes "$NOJOB"
OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
is "$NET_SCHEDULED" 1 "the card's settings are still given back"
has 'given back on "Ethernet0" except (type these by hand): WINS servers 192.0.2.40; DNS suffix corp.example; VLAN id 30 set in the card' "$T/log" "WINS, suffix and VLAN id are named as not restored"
has 'address=192.0.2.10 mask=255.255.255.0 gateway=192.0.2.1 gwmetric=5 >>' "$NETC_F" "the gateway's metric goes with the gateway"
has 'netsh interface ipv4 set interface interface="%NIC%" metric=15 >>' "$NETC_F" "the interface metric set by hand is given back"
has 'NOT given back (not a network card but a virtual adapter (COMPOSITEBUS: a team' "$T/log" "a team adapter is named and not applied"
lacks '10.9.9.9' "$NETC_F" "the team's address is not put on the card"
seed; iface "$G2" 0 "10.9.9.9" "255.255.255.0" "" "" "Team1" 'COMPOSITEBUS\MS_IMPLAT_MP\5&1'
win teamonly "$NOJOB"; OPT=(); HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" run
case "$NET_RESULT" in "not-restored (the fixed settings are on virtual adapters only"*) ok "settings on a team only: not restored, with the reason" ;; *) fail "RESULT: $NET_RESULT" ;; esac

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
if exist "%FB%\hcimig-net.cmd" call "%FB%\hcimig-net.cmd"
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

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
