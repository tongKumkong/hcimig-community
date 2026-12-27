#!/bin/sh
# Test the "no Found New Hardware at every sign-in" and "USB pointer device" parts of
# bootimg/rootfs/usr/lib/hcimig/finalize.sh (win_quiet_hw, win_usb_pointer, win_cpu_drivers, hw_cmd_lines and
# the one-time service of the "guesttools" block) in a container:
#   scripts/test-finalize-winhw.sh
# A directory stands in for the mounted Windows volume, with SYSTEM and
# SOFTWARE hives made on the spot. What is checked is the decision (only a
# Windows before Vista), the record, the service and the text of the script.
# The script itself cannot run here: what a real Windows Server 2003 does
# with it is a matter for the lab.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-winhw.sh --inside
fi
need="jq hivexget hivexsh hivexregedit python3 iconv"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/winhw.XXXXXX); trap 'rm -rf "$T"' EXIT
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
# What writes a registry file (hcimig hive) has its own test: test-finalize-winwrite.sh.
HCIMIG_BIN=$T/hcimig; printf '#!/bin/sh\ncase "$2" in settle) cp "$3" "$4"; echo clean ;; put) cat "$3" > "$4" ;; esac\n' > "$HCIMIG_BIN"; chmod +x "$HCIMIG_BIN"
for b in winwrite winvirtio guesttools; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
type win_quiet_hw >/dev/null 2>&1 && type hw_cmd_lines >/dev/null 2>&1 && type firstboot_windows >/dev/null 2>&1 && ok "the functions load on their own" || { fail "functions not found"; exit 1; }
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"

# win NAME BUILD: a Windows volume whose SOFTWARE hive names BUILD ("" = none).
win() {
  R=$T/$1; rm -rf "$R"; mkdir -p "$R/WINDOWS/system32/config" "$R/WINDOWS/Temp"
  H=$R/WINDOWS/system32/config/SYSTEM; SW=$R/WINDOWS/system32/config/SOFTWARE
  python3 "$T/mkhive.py" "$H" || fail "$1: SYSTEM hive not made"
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services]\r\n\r\n' > "$T/s.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/s.reg" 2>"$T/err" || fail "$1: SYSTEM seed: $(cat "$T/err")"
  python3 "$T/mkhive.py" "$SW" || fail "$1: SOFTWARE hive not made"
  if [ -n "$2" ]; then
    printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion]\r\n"CurrentBuildNumber"="%s"\r\n\r\n' "$2" > "$T/sw.reg"
    hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/sw.reg" 2>"$T/err" || fail "$1: SOFTWARE seed: $(cat "$T/err")"
  fi
  FB=$R/WINDOWS/Temp/hcimig-firstboot
}
run() {
  : > "$T/log"; WARNINGS=0; TOOLS_SCHEDULED=""; NET_SCHEDULED=""
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_quiet_hw "$R"
  win_usb_pointer "$R" "$H" ControlSet001 "$REG"
  win_cpu_drivers "$R" "$H" ControlSet001 "$REG"
  firstboot_windows "$R" ControlSet001 "$REG"
  [ "$FIRSTBOOT_PLACED" = 1 ] && { hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/err" || fail "the service lines do not merge: $(cat "$T/err")"; }
  HWC=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-hw.cmd"); RUNS=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-run.cmd")
}
CPUINFO=/dev/null # no virtual processor, but where a test says so
svc() { hivexget "$H" '\ControlSet001\Services\hcimig-vmtools' "$1" 2>/dev/null | tr -d '\r'; }
# ptr: the tablet entry's ConfigFlags in the hive, as a number ("" = no entry).
ptr() { local v; v=$(hivexget "$H" '\ControlSet001\Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7' ConfigFlags 2>/dev/null | tr -dc '0-9a-fA-Fx'); [ -n "$v" ] && echo $(( v )); }

# 1. Windows Server 2003 (build 3790): the step is placed.
win w2003 3790; OPT=(); run
is "$HW_SCHEDULED" 1 "Server 2003: scheduled"
is "$FIRSTBOOT_PLACED" 1 "the one-time service is placed for this alone"
is "$(svc ImagePath)" '%SystemRoot%\System32\cmd.exe /c start "hcimig" /min %SystemRoot%\System32\cmd.exe /c %SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd' "the service runs the one script"
has 'new hardware: this Windows (build 3790)' "$T/log" "the record says what will be done"
has 'hcimig-hw.log' "$T/log" "and where the result is"
has '##hcimig step=registry status=fact key=quiet_new_hardware msg=scheduled for the first start (build 3790)' "$T/log" "a fact line for the bundle"
is "$WARNINGS" 0 "no warning"
[ -s "$FB/hcimig-hw.cmd" ] && [ "$(grep -c $'\r$' "$FB/hcimig-hw.cmd")" = "$(wc -l < "$FB/hcimig-hw.cmd")" ] && ok "the device script is there, with Windows line ends" || fail "device script missing or with Unix line ends"
printf '%s\n' "$RUNS" | grep -qxF 'set LOG=%SystemRoot%\Temp\hcimig-hw.log' && ok "the run script's log is the devices' log when nothing else is scheduled" || fail "LOG: $(printf '%s\n' "$RUNS" | grep '^set LOG')"
a=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-hw.cmd"' | cut -d: -f1); b=$(printf '%s\n' "$RUNS" | grep -n -x ':remove' | cut -d: -f1)
[ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ] && ok "the device script is called before the service removes itself" || fail "order in the run script: call at ${a:-none}, remove at ${b:-none}"
printf '%s\n' "$RUNS" | grep -qF 'sc delete hcimig-vmtools' && printf '%s\n' "$RUNS" | tail -1 | grep -qF 'rd /s /q "%FB%"' && ok "the service and the folder are removed at the end" || fail "no removal"
# The script's text: which devices, and what must never be touched.
SCAN=$(printf '%s\n' "$HWC" | grep '^for %%B')
for id in 'VEN_1AF4&DEV_1003' 'VEN_1033&DEV_0194' 'QEMU0002' 'VEN_1AF4&DEV_1002'; do
  case "$SCAN" in *"/c:\"$id\""*) ok "looked for: $id" ;; *) fail "not looked for: $id" ;; esac
done
for id in 'DEV_1000' 'DEV_1001' 'DEV_1004' 'DEV_1041' 'DEV_1042' 'DEV_1048' 'VEN_8086' 'VEN_10EC' 'VEN_1AF4&"' 'VEN_1AF4"'; do
  case "$SCAN" in *"$id"*) fail "a network card, a disk controller or a whole vendor is in the list: $id" ;; *) ok "never looked for: $id" ;; esac
done
case "$SCAN" in *'in (PCI ACPI)'*'Enum\%%B'*'if /i not "%%I"=="%%D" call :quiet "%%I"') ok "only the devices' own entries under Enum\\PCI and Enum\\ACPI are visited" ;; *) fail "scan line: $SCAN" ;; esac
q=$(printf '%s\n' "$HWC" | sed -n '/^:quiet$/,$p')
s=$(printf '%s\n' "$q" | grep -n -F '/v Service' | cut -d: -f1); d=$(printf '%s\n' "$q" | grep -n -F '/v Driver' | cut -d: -f1); w=$(printf '%s\n' "$q" | grep -n -F 'reg add' | cut -d: -f1)
[ -n "$s" ] && [ -n "$d" ] && [ -n "$w" ] && [ "$s" -lt "$w" ] && [ "$d" -lt "$w" ] && ok "a device with a driver is left before anything is written" || fail "driver checks: $q"
[ "$(printf '%s\n' "$HWC" | grep -c 'reg add')" = 3 ] && printf '%s\n' "$q" | grep -qF 'reg add "%~1" /v ConfigFlags /t REG_DWORD /d 64 /f' && ok "the one thing written here: ConfigFlags 0x40 on that device (the others are the pointer's and the processor drivers')" || fail "writes: $(printf '%s\n' "$HWC" | grep 'reg add')"
printf '%s\n' "$HWC" | grep -q 'reg delete\|sc \|del \|netsh' && fail "the device script does more than it says" || ok "nothing is deleted or configured otherwise"
printf '%s\n' "$q" | grep -F 'reg add' | grep -qF '>> "%HWLOG%"' && ok "every device changed is named in the log" || fail "no log line per device"
[ "$(printf '%s\n' "$HWC" | grep -c '^call :all$')" = 2 ] && [ "$(printf '%s\n' "$HWC" | grep -c '^call :scan$')" = 1 ] && ok "done at once and once more later" || fail "passes: $(printf '%s\n' "$HWC" | grep -c '^call :all$')"
# The USB pointer device of the platform: disabled offline, and by the script for other names.
is "$HW_POINTER" 1 "Server 2003: the USB pointer step is taken"
is "$(ptr)" 65 "a new entry for the platform's USB pointer device: disabled and not asked about (0x41)"
has 'USB pointer: this Windows (build 3790) does not finish a shutdown or restart' "$T/log" "the record says why"
has 'usb_pointer_off=0' "$T/log" "and names the switch"
has '##hcimig step=registry status=fact key=usb_pointer msg=disabled (build 3790; ConfigFlags 0x41' "$T/log" "a fact line for the bundle"
[ "$(printf '%s\n' "$HWC" | grep -c '^call :pointer$')" = 1 ] && ok "the first-start script looks for the device under other names" || fail "no pointer pass"
P=$(printf '%s\n' "$HWC" | sed -n '/^:pointer$/,/^:scan$/p')
case "$P" in *'Enum\USB\Vid_0627&Pid_0001" 2^>nul'*'call :ptroff "%%I"'*) ok "only entries of that one USB device are visited" ;; *) fail "pointer lines: $P" ;; esac
printf '%s\n' "$P" | grep -qxF 'set /a "NEW=%CF% | 1"' && printf '%s\n' "$P" | grep -qF 'reg add "%~1" /v ConfigFlags /t REG_DWORD /d %NEW% /f' && ok "one bit is added to the flags the entry has" || fail "pointer write: $P"
printf '%s\n' "$P" | grep -qxF 'if "%BIT%"=="1" goto :eof' && ok "an entry already disabled is left alone" || fail "no check for the bit"
printf '%s\n' "$P" | grep -F 'reg add' | grep -qF '>> "%HWLOG%"' && ok "every entry changed is named in the log" || fail "no log line for the pointer"
# A source that knows the device already (it ran on this platform before): its other flags stay.
win seen 3790; OPT=()
printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Enum]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Enum\\USB]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Enum\\USB\\Vid_0627&Pid_0001]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Enum\\USB\\Vid_0627&Pid_0001\\28754-0000:00:18.7-7]\r\n"ConfigFlags"=dword:00000004\r\n"Service"="HidUsb"\r\n\r\n' > "$T/e.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/e.reg" 2>"$T/err" || fail "seed of an existing entry: $(cat "$T/err")"
run
is "$(ptr)" 5 "an entry that exists keeps its flags and gets the bit (0x4 -> 0x5)"
is "$(hivexget "$H" '\ControlSet001\Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7' Service 2>/dev/null | tr -d '\r')" HidUsb "its other values are untouched"

# 2. Windows XP (build 2600): the same.
win xp 2600; OPT=(); run
is "$HW_SCHEDULED" 1 "Windows XP: scheduled"

# 3. Vista / Server 2008 and later: nothing.
for b in 6001 7601 9600 20348; do
  win "w$b" "$b"; OPT=(); run
  [ -z "$HW_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && [ ! -e "$FB" ] && ! hivexsh "$H" <<<'cd \ControlSet001\Services\hcimig-vmtools' >/dev/null 2>&1 && [ -z "$(ptr)" ] && ok "build $b: nothing placed, the USB pointer device left alone" || fail "build $b: something was placed"
done

# 4. The build is not known: nothing (never guessed).
win nobuild ""; OPT=(); run
[ -z "$HW_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && ok "build not known: nothing placed" || fail "build not known: placed"

# 5. Switched off, each on its own and both.
win off 3790; OPT=([quiet_new_hardware]=0 [usb_pointer_off]=0); run
[ -z "$HW_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && [ ! -e "$FB" ] && ok "both switched off: nothing placed" || fail "switched off, but placed"
has 'quiet_new_hardware=0' "$T/log" "and the record says so"
has 'usb_pointer_off=0). On Sangfor HCI close the web console' "$T/log" "and tells what to do by hand instead"
is "$(ptr)" "" "no entry is made"
win offq 3790; OPT=([quiet_new_hardware]=0); run
[ -z "$HW_QUIET" ] && [ "$HW_POINTER" = 1 ] && [ "$FIRSTBOOT_PLACED" = 1 ] && ok "quiet_new_hardware=0 alone: the pointer step stays" || fail "quiet off: quiet=$HW_QUIET pointer=$HW_POINTER placed=$FIRSTBOOT_PLACED"
printf '%s\n' "$HWC" | grep -qx 'call :scan' && fail "the script still marks devices though that was switched off" || ok "the script then only looks for the pointer device"
is "$(ptr)" 65 "and the entry is made"
win offp 3790; OPT=([usb_pointer_off]=0); run
[ "$HW_QUIET" = 1 ] && [ -z "$HW_POINTER" ] && ok "usb_pointer_off=0 alone: the new-hardware step stays" || fail "pointer off: quiet=$HW_QUIET pointer=$HW_POINTER"
printf '%s\n' "$HWC" | grep -qx 'call :pointer' && fail "the script still looks for the pointer device" || ok "the script then leaves the pointer device alone"
is "$(ptr)" "" "no entry is made then"

# 6. With fixed network settings scheduled as well: one service, both parts, the network first.
win both 3790; OPT=(); : > "$T/log"; TOOLS_SCHEDULED=""; NET_SCHEDULED=1
REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
win_quiet_hw "$R"; win_usb_pointer "$R" "$H" ControlSet001 "$REG"; firstboot_windows "$R" ControlSet001 "$REG"
RUNS=$(tr -d "\r" < "$FB/hcimig-run.cmd")
n=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-net.cmd"' | cut -d: -f1); h=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-hw.cmd"' | cut -d: -f1)
[ -n "$n" ] && [ -n "$h" ] && [ "$n" -lt "$h" ] && ok "network settings first, then the devices" || fail "order: net ${n:-none}, hw ${h:-none}"
printf '%s\n' "$RUNS" | grep -qxF 'set LOG=%SystemRoot%\Temp\hcimig-net.log' && ok "the run script's log stays the network's" || fail "LOG changed"

# 7. fix_windows calls it before the one-time service is written.
[ "$(grep -c '^  win_quiet_hw "\$P"' "$FIN")" = 1 ] && [ "$(grep -n '^  win_quiet_hw "\$P"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "the adaptation asks for it before it writes the one-time service" || fail "call order in fix_windows"

# 8. A device a driver was copied in for is given its driver, not silenced.
win staged 3790; OPT=()
D=$R/WINDOWS/Drivers/hcimig-virtio; mkdir -p "$D/vioserial" "$D/nusb3" "$D/balloon"
printf '[Version]\r\nClass=System\r\n[Std]\r\n%%d%% = Dev, PCI\\VEN_1AF4&DEV_1003&SUBSYS_00031AF4&REV_00\r\n' > "$D/vioserial/vioser.inf"
printf '[Version]\r\n[RENESAS]\r\n%%d%% = NUSB3XHC, PCI\\VEN_1033&DEV_0194&REV_03\r\n' | iconv -f UTF-8 -t UTF-16LE > "$D/nusb3/NUSB3XHC.INF"
printf '[Version]\r\n%%d%% = B, PCI\\VEN_1AF4&DEV_1002&SUBSYS_00051AF4\r\n' > "$D/balloon/balloon.inf"
run
SCAN=$(printf '%s\n' "$HWC" | grep '^for %%B')
for id in 'VEN_1AF4&DEV_1003' 'VEN_1033&DEV_0194' 'VEN_1AF4&DEV_1002'; do
  case "$SCAN" in *"$id"*) fail "a device with a copied driver is still marked: $id" ;; *) ok "a copied driver names it, so it is never marked: $id" ;; esac
done
for id in 'QEMU0002' 'VEN_1AF4&DEV_1005' 'VEN_1B36&DEV_000D'; do
  case "$SCAN" in *"/c:\"$id\""*) ok "no driver exists for it, still marked: $id" ;; *) fail "dropped from the list without a driver: $id" ;; esac
done
has "a driver from the platform's tools image was copied in for: VEN_1AF4&DEV_1002 VEN_1AF4&DEV_1003 VEN_1033&DEV_0194" "$T/log" "the record names the devices that get a driver (a UTF-16 INF is read too)"
has 'No driver for this Windows exists for: VEN_1AF4&DEV_1005' "$T/log" "and those that have none"
# Every device of the list has a driver: nothing is scheduled for it.
win allstaged 3790; OPT=([usb_pointer_off]=0)
D=$R/WINDOWS/Drivers/hcimig-virtio; mkdir -p "$D/all"
for id in $HW_IDS; do printf '%%d%% = X, PCI\\%s\r\n' "$id" >> "$D/all/all.inf"; done
run
[ -z "$HW_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && ok "a driver for every device: no script is placed" || fail "all staged, but scheduled=$HW_SCHEDULED placed=$FIRSTBOOT_PLACED"
has 'not needed: a driver is in place for each' "$T/log" "and the record says so"

# 9. The platform's signing certificates for a Windows before 10 (win_trust_drivers).
swver() { printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion]\r\n"CurrentVersion"="%s"\r\n\r\n' "$1" > "$T/v.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/v.reg" 2>"$T/err" || fail "version seed: $(cat "$T/err")"; }
blob() { hivexget "$SW" "\\Microsoft\\SystemCertificates\\$1\\Certificates\\$2" Blob 2>/dev/null | od -An -v -tx1 | tr -d ' \n'; }
want() { { printf '\040\0\0\0\001\0\0\0'; python3 -c 'import sys,struct,os; sys.stdout.buffer.write(struct.pack("<I", os.path.getsize(sys.argv[1])))' "$1"; cat "$1"; } | od -An -v -tx1 | tr -d ' \n'; }
TD=$T/tools; mkdir -p "$TD/viostor" "$TD/cert"; export HCIMIG_TOOLS_DIR=$TD
head -c 955 /dev/urandom > "$TD/cert/SfVirtioSha1Root.cer"; head -c 1703 /dev/urandom > "$TD/cert/SfVirtioSha1Mediate.cer"; head -c 1386 /dev/urandom > "$T/leaf.der"
{ echo '-----BEGIN CERTIFICATE-----'; base64 -w 64 "$T/leaf.der"; echo '-----END CERTIFICATE-----'; } > "$TD/cert/sfvirtiosha1.CER"   # a text file, and another spelling of its name
th() { sha1sum "$1" | cut -c1-40 | tr 'a-f' 'A-F'; }
RT=$(th "$TD/cert/SfVirtioSha1Root.cer"); MT=$(th "$TD/cert/SfVirtioSha1Mediate.cer"); LT=$(th "$T/leaf.der")
REALPIN=$WIN_TRUST_ROOT
trust() { win_trust_drivers "$SW"; soft_write "$SW"; }
is "$REALPIN" 0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43 "the root that may be added is DigiCert Assured ID Root CA, by its fingerprint"
# Another root than the expected one: nothing is added.
win trustbad 3790; swver 5.2; OPT=(); : > "$T/log"; WARNINGS=0
trust
[ -z "$WIN_TRUST" ] && [ -z "$(blob ROOT "$RT")" ] && [ -z "$(blob TrustedPublisher "$LT")" ] && ok "an unexpected root: nothing is added" || fail "an unexpected root was added"
is "$WARNINGS" 1 "and that is a warning"
has "is not the one expected" "$T/log" "which names the fingerprint found"
# The expected root (the test's own, by its fingerprint).
WIN_TRUST_ROOT=$RT
win trust 3790; swver 5.2; OPT=(); : > "$T/log"; WARNINGS=0
trust
is "$WIN_TRUST" 1 "Server 2003: the three certificates are added"
is "$(blob ROOT "$RT")" "$(want "$TD/cert/SfVirtioSha1Root.cer")" "the root, under its fingerprint, as one property holding the certificate"
is "$(blob CA "$MT")" "$(want "$TD/cert/SfVirtioSha1Mediate.cer")" "the authority between"
is "$(blob TrustedPublisher "$LT")" "$(want "$T/leaf.der")" "the maker's own, decoded from a text file"
has "added: ROOT:$RT CA:$MT TrustedPublisher:$LT" "$T/log" "the record names store and fingerprint of each"
has 'Undo: certmgr.msc' "$T/log" "and how to undo it"
is "$WARNINGS" 0 "no warning"
is "$(hivexget "$SW" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -d '\r')" 3790 "the rest of the hive is as it was"
# Switched off; a Windows that needs none of it; a tools image without the certificates.
win trustoff 3790; swver 5.2; OPT=([trust_platform_drivers]=0); : > "$T/log"
trust
[ -z "$WIN_TRUST" ] && [ -z "$(blob ROOT "$RT")" ] && ok "trust_platform_drivers=0: nothing is added" || fail "switched off, but added"
has 'trust_platform_drivers=0' "$T/log" "and the record says what Windows will then do"
# Vista to 8.1: the same three and the root of the time stamps (the lab, 2026-12-15: a Windows 7
# refused the network driver as "unsigned" at its first start).
is "$WIN_TRUST_ROOT_TS" DDFB16CD4931C973A2037D3FC83A4D7D775D05E4 "the second root that may be added is DigiCert Trusted Root G4, by its fingerprint"
[ -z "$(blob ROOT "$(th "$TD/cert/SfVirtioSha1Mediate.cer")")" ] || fail "an authority between ended up among the roots"
head -c 1428 /dev/urandom > "$TD/cert/SfVirtioSha256Root.cer"; GT=$(th "$TD/cert/SfVirtioSha256Root.cer"); REALTS=$WIN_TRUST_ROOT_TS
win trusttsbad 7601; swver 6.1; OPT=(); : > "$T/log"; WARNINGS=0
trust
[ -z "$WIN_TRUST" ] && [ -z "$(blob ROOT "$GT")" ] && [ -z "$(blob ROOT "$RT")" ] && [ "$WARNINGS" = 1 ] && ok "Windows 7, an unexpected second root: nothing is added, and that is a warning" || fail "an unexpected second root was added"
WIN_TRUST_ROOT_TS=$GT
win trust5 3790; swver 5.2; OPT=(); : > "$T/log"; trust
[ "$WIN_TRUST" = 1 ] && [ -z "$(blob ROOT "$GT")" ] && ok "Server 2003: the second root is not added, its drivers do not need it" || fail "Server 2003 got the second root"
for v in 6.0 6.1 6.2 6.3; do
  win "trust$v" 7601; swver "$v"; OPT=(); : > "$T/log"; WARNINGS=0
  trust
  [ "$WIN_TRUST" = 1 ] && [ "$(blob ROOT "$RT")" = "$(want "$TD/cert/SfVirtioSha1Root.cer")" ] && [ "$(blob ROOT "$GT")" = "$(want "$TD/cert/SfVirtioSha256Root.cer")" ] \
    && [ "$(blob CA "$MT")" = "$(want "$TD/cert/SfVirtioSha1Mediate.cer")" ] && [ "$(blob TrustedPublisher "$LT")" = "$(want "$T/leaf.der")" ] && [ "$WARNINGS" = 0 ] \
    && ok "Windows $v: the three certificates and the root of the time stamps are added" || fail "Windows $v: $(cat "$T/log")"
done
# Once more on the same hive, with one certificate an administrator has limited: left as they are.
printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\SystemCertificates\\ROOT\\Certificates\\%s]\r\n"Blob"=hex:01,02,03\r\n\r\n' "$RT" > "$T/lim.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/lim.reg"; H0=$(sha256sum < "$SW"); : > "$T/log"
trust
[ -z "$WIN_TRUST" ] && [ "$(blob ROOT "$RT")" = 010203 ] && [ "$(sha256sum < "$SW")" = "$H0" ] && has "has the certificates of the platform's drivers already" "$T/log" "certificates that are there already are left exactly as they are" || fail "a certificate that was there was changed"
win trustsome 7601; swver 6.1; OPT=(); : > "$T/log"
printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\SystemCertificates]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\SystemCertificates\\ROOT]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\SystemCertificates\\ROOT\\Certificates]\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\SystemCertificates\\ROOT\\Certificates\\%s]\r\n"Blob"=hex:01,02,03\r\n\r\n' "$RT" > "$T/lim.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/lim.reg"
trust
[ "$WIN_TRUST" = 1 ] && [ "$(blob ROOT "$RT")" = 010203 ] && [ -n "$(blob ROOT "$GT")" ] && [ -n "$(blob TrustedPublisher "$LT")" ] && ok "one is there already: only the missing ones are added" || fail "partly there: $(cat "$T/log")"
# Windows 10 / Server 2016 and newer call themselves 6.3 too: nothing.
win trust10 14393; swver 6.3; printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion]\r\n"CurrentMajorVersionNumber"=dword:0000000a\r\n\r\n' > "$T/ten.reg"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$SW" "$T/ten.reg"; OPT=(); : > "$T/log"
trust
[ -z "$WIN_TRUST" ] && [ ! -s "$T/log" ] && [ -z "$(blob ROOT "$RT")" ] && ok "Windows 10 / Server 2016 and newer: nothing is added and nothing said" || fail "Windows 10: touched"
# An older tools image without the second root: the three alone.
rm -f "$TD/cert/SfVirtioSha256Root.cer"; win trustold 7601; swver 6.1; OPT=(); : > "$T/log"; WARNINGS=0
trust
[ "$WIN_TRUST" = 1 ] && [ -n "$(blob ROOT "$RT")" ] && [ "$WARNINGS" = 0 ] && ok "a tools image without the second root: the three are added" || fail "older tools image: $(cat "$T/log")"
WIN_TRUST_ROOT_TS=$REALTS
rm -f "$TD/cert/SfVirtioSha1Mediate.cer"
win trustpart 2600; swver 5.1; OPT=(); : > "$T/log"; WARNINGS=0
trust
[ -z "$WIN_TRUST" ] && [ -z "$(blob ROOT "$RT")" ] && ok "Windows XP, one of the three certificates missing: none is added" || fail "a part of the chain was added"
WIN_TRUST_ROOT=$REALPIN; unset HCIMIG_TOOLS_DIR
grep -q '^      \[ -n "\$swh" \] && win_trust_drivers "\$swh"' "$FIN" && ok "the adaptation calls it when it has copied drivers in" || fail "win_trust_drivers is not called"
grep -q 'f=$(ci "$tools" nusb3 "$arch")' "$FIN" && ok "the USB 3.0 controller driver is copied in for a Windows before Vista" || fail "nusb3 is not staged"

# 10. The stores of the source's shadow copies that the copy did not read (win_dead_stores).
vss() { # NAME BUILD: one run of the step and the one-time service on a fresh tree
  win "$1" "$2"; : > "$T/log"; WARNINGS=0; TOOLS_SCHEDULED=""; NET_SCHEDULED=""; HW_SCHEDULED=""
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_dead_stores "$R"; firstboot_windows "$R" ControlSet001 "$REG"
  VSC=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-vss.cmd"); RUNS=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-run.cmd")
}
OPT=(); vss v0 20348
[ -z "$VSS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && [ ! -e "$FB" ] && ok "the copy read every store (no word from the agent): nothing placed" || fail "placed without the agent's word"
OPT=([shadow_stores_not_read]="31 file(s), 4.1 GiB"); vss v1 20348
is "$VSS_SCHEDULED" 1 "stores not read, Server 2022: scheduled"
is "$FIRSTBOOT_PLACED" 1 "the one-time service is placed for it alone"
grep -q 'shadow copy storage: 31 file(s), 4.1 GiB of the source' "$T/log" && grep -q 'dead_shadow_storage' "$T/log" && ok "the record says how much and what happens at the first start" || fail "record: $(cat "$T/log")"
printf '%s\n' "$RUNS" | grep -qxF 'set LOG=%SystemRoot%\Temp\hcimig-vss.log' && printf '%s\n' "$RUNS" | grep -qxF 'if defined PARTS if exist "%FB%\hcimig-vss.cmd" call "%FB%\hcimig-vss.cmd"' && ok "the run script calls the part and logs to its log" || fail "run script: $RUNS"
printf '%s\n' "$VSC" | grep -qF '"%SystemRoot%\System32\vssadmin.exe" list shadows' && printf '%s\n' "$VSC" | grep -qxF 'if not "%VSN%"=="0" goto vsalive' && printf '%s\n' "$VSC" | grep -qxF 'if "%VSOK%"=="0" goto vsnotool' && ok "nothing is deleted while Windows lists a shadow copy, or cannot be asked" || fail "the guards are missing"
a=$(printf '%s\n' "$VSC" | grep -n -xF 'if not "%VSN%"=="0" goto vsalive' | cut -d: -f1); d=$(printf '%s\n' "$VSC" | grep -n -F 'do call :vsvol' | cut -d: -f1)
[ -n "$a" ] && [ -n "$d" ] && [ "$a" -lt "$d" ] && ok "the question comes before the first volume is looked at" || fail "order: ask ${a:-none}, volumes ${d:-none}"
printf '%s\n' "$VSC" | grep -qF 'System Volume Information\{*}%VSSFX%"' && printf '%s\n' "$VSC" | grep -qxF 'set VSSFX={3808876b-c176-4e48-b7ae-04046e6cc752}' && ok "only store files are named: {id}{3808876b-...}" || fail "the file pattern is wrong"
[ "$(printf '%s\n' "$VSC" | grep -c '^del ')" = 2 ] && printf '%s\n' "$VSC" | grep -qxF 'del /f /a /q "%~1" >nul 2>&1' && printf '%s\n' "$VSC" | grep -qxF 'del /f /q "%VSTMP%" >nul 2>&1' && ok "two deletes in all: a store file, and the script's own list" || fail "other deletes: $(printf '%s\n' "$VSC" | grep '^del ')"
# The pattern, tried on names: a store matches, the catalogue and other files do not.
mkdir -p "$T/svi" && ( cd "$T/svi" && : > '{3808876b-c176-4e48-b7ae-04046e6cc752}' && : > '{0a1b2c3d-0000-1111-2222-333344445555}{3808876b-c176-4e48-b7ae-04046e6cc752}' && : > 'tracking.log' && : > '{0a1b2c3d-0000-1111-2222-333344445555}' )
m=$(cd "$T/svi" && ls -d '{'*'}{3808876b-c176-4e48-b7ae-04046e6cc752}' 2>/dev/null | wc -l | tr -d ' ')
is "$m" 1 "the pattern takes the one store among four names"
! printf '%s\n' "$VSC" | grep -v '^rem ' | grep -v '^for /f ' | grep -q '[()]' && ok "no round bracket in the script's lines but the for loops' own (cmd would read it as a block)" || fail "a bracket in: $(printf '%s\n' "$VSC" | grep -v '^rem ' | grep '[()]' | grep -v "^for /f")"
OPT=([shadow_stores_not_read]="2 file(s), 300 MiB" [drop_dead_shadow_storage]=0); vss v2 20348
[ -z "$VSS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && grep -q 'drop_dead_shadow_storage=0' "$T/log" && ok "switched off: nothing placed, the record says the files stay" || fail "switched off, but placed"
OPT=([shadow_stores_not_read]="2 file(s), 300 MiB"); vss v3 3790
[ -z "$VSS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && grep -q 'not built for this Windows (build 3790)' "$T/log" && ok "Windows before Vista: not done, and said" || fail "Server 2003: placed"
OPT=([shadow_stores_not_read]="2 file(s), 300 MiB"); win v4 20348; : > "$T/log"; TOOLS_SCHEDULED=""; NET_SCHEDULED=1; HW_SCHEDULED=""
REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
win_dead_stores "$R"; firstboot_windows "$R" ControlSet001 "$REG"; RUNS=$(tr -d "\r" < "$FB/hcimig-run.cmd")
n=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-net.cmd"' | cut -d: -f1); v=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-vss.cmd"' | cut -d: -f1)
[ -n "$n" ] && [ -n "$v" ] && [ "$n" -lt "$v" ] && ok "with network settings: those first, then the stores" || fail "order: net ${n:-none}, vss ${v:-none}"
[ "$(grep -n '^  win_dead_stores "\$P"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "the adaptation calls it before the one-time service is written" || fail "win_dead_stores is not called in time"
OPT=()

# 11. The new VM's data disks online at the first start (win_disks_online).
dsk() { # NAME BUILD NDISK [SanPolicy]: one run of the step and the one-time service on a fresh tree
  win "$1" "$2"; : > "$T/log"; WARNINGS=0; TOOLS_SCHEDULED=""; NET_SCHEDULED=""; HW_SCHEDULED=""; VSS_SCHEDULED=""; NDISK=$3
  if [ -n "${4:-}" ]; then
    printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\partmgr]\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\partmgr\\Parameters]\r\n"SanPolicy"=dword:0000000%s\r\n\r\n' "$4" > "$T/p.reg"
    hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/p.reg" 2>"$T/err" || fail "$1: policy seed: $(cat "$T/err")"
  fi
  REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_disks_online "$R" "$H" ControlSet001 "$REG"; firstboot_windows "$R" ControlSet001 "$REG"
  DKC=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-disks.cmd"); RUNS=$(tr -d "\r" 2>/dev/null < "$FB/hcimig-run.cmd")
}
pol() { hivexget "$H" '\ControlSet001\Services\partmgr\Parameters' SanPolicy 2>/dev/null | tr -dc '0-9'; }
OPT=(); dsk d1 20348 6 2
is "$DISKS_SCHEDULED" 1 "policy \"offline for shared buses\", six disks: scheduled"
is "$FIRSTBOOT_PLACED" 1 "the one-time service is placed for it alone"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/err" && is "$(pol)" 1 "the copied registry says online for the first start" || fail "merge: $(cat "$T/err")"
grep -q 'disks: this Windows brings a disk it meets in a new place online by its new-disk policy, which is "offline for shared buses" here' "$T/log" && grep -q 'new_disk_policy msg=online for the first start, then back to: offline for shared buses' "$T/log" && ok "the record says what the policy was and what happens" || fail "record: $(cat "$T/log")"
printf '%s\n' "$RUNS" | grep -qxF 'set LOG=%SystemRoot%\Temp\hcimig-disks.log' && printf '%s\n' "$RUNS" | grep -qxF 'if defined PARTS if exist "%FB%\hcimig-disks.cmd" call "%FB%\hcimig-disks.cmd"' && ok "the run script calls the part and logs to its log" || fail "run script: $RUNS"
printf '%s\n' "$DKC" | grep -qxF 'reg add "%DKKEY%" /v SanPolicy /t REG_DWORD /d 2 /f >> "%DKLOG%" 2>&1' && printf '%s\n' "$DKC" | grep -qxF 'set DKKEY=HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters' && ok "the first start puts the source's value back" || fail "script: $DKC"
printf '%s\n' "$DKC" | grep -qxF 'echo san policy=OfflineShared> "%DKTMP%"' && printf '%s\n' "$DKC" | grep -qxF 'echo list disk>> "%DKTMP%"' && ok "the running Windows is told too, and the list of disks goes into the log" || fail "script: $DKC"
w=$(printf '%s\n' "$DKC" | grep -n -xF 'ping -n 21 127.0.0.1 >nul' | cut -d: -f1); r=$(printf '%s\n' "$DKC" | grep -n -F 'reg add' | cut -d: -f1)
[ -n "$w" ] && [ -n "$r" ] && [ "$w" -lt "$r" ] && ok "Windows gets a moment to meet every disk before the policy goes back" || fail "order: wait ${w:-none}, put back ${r:-none}"
! printf '%s\n' "$DKC" | grep -v '^rem ' | grep -q '[()]' && ok "no round bracket in the script's lines (cmd would read it as a block)" || fail "a bracket in: $(printf '%s\n' "$DKC" | grep -v '^rem ' | grep '[()]' | head -1)"
OPT=(); dsk d2 20348 3 ""
is "$DISKS_SCHEDULED" 1 "no value in the registry (the edition's own default): scheduled"
printf '%s\n' "$DKC" | grep -qxF 'reg delete "%DKKEY%" /v SanPolicy /f >> "%DKLOG%" 2>&1' && ! printf '%s\n' "$DKC" | grep -q 'san policy=' && ok "the first start takes the value away again, and names no policy to diskpart" || fail "script: $DKC"
hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/err" && is "$(pol)" 1 "the key is made where the system had none" || fail "merge without the key: $(cat "$T/err")"
OPT=(); dsk d3 20348 4 1
[ -z "$DISKS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && grep -q 'new_disk_policy msg=online already' "$T/log" && ok "policy online already: nothing placed" || fail "online already, but placed"
OPT=(); dsk d4 20348 1 2
[ -z "$DISKS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && [ ! -s "$T/log" ] && ok "a VM with one disk: nothing placed, nothing said" || fail "one disk, but placed or said"
OPT=(); dsk d5 3790 4 ""
[ -z "$DISKS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && ok "Windows before Vista (no such policy): nothing placed" || fail "Server 2003: placed"
OPT=([fix_disks_online]=0); dsk d6 20348 4 3
[ -z "$DISKS_SCHEDULED" ] && [ -z "$FIRSTBOOT_PLACED" ] && grep -q 'which is "offline" here, and nothing is done about it (fix_disks_online=0)' "$T/log" && ok "switched off: nothing placed, the record says disks may come up offline" || fail "switched off: $(cat "$T/log")"
OPT=(); win d7 20348; : > "$T/log"; TOOLS_SCHEDULED=""; NET_SCHEDULED=1; HW_SCHEDULED=""; VSS_SCHEDULED=1; NDISK=2
REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
win_disks_online "$R" "$H" ControlSet001 "$REG"; firstboot_windows "$R" ControlSet001 "$REG"; RUNS=$(tr -d "\r" < "$FB/hcimig-run.cmd")
v=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-vss.cmd"' | cut -d: -f1); d=$(printf '%s\n' "$RUNS" | grep -n -F 'call "%FB%\hcimig-disks.cmd"' | cut -d: -f1)
[ -n "$v" ] && [ -n "$d" ] && [ "$v" -lt "$d" ] && ok "with the other parts: network and stores first, then the policy" || fail "order: vss ${v:-none}, disks ${d:-none}"
[ "$(grep -n '^  win_disks_online "\$P"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "the adaptation calls it before the one-time service is written" || fail "win_disks_online is not called in time"
OPT=(); VSS_SCHEDULED=""; DISKS_SCHEDULED=""; unset NDISK

# 11b. Disks that came from iSCSI storage (win_iscsi). The keys are as a Windows Server 2025
#      in the lab had them.
CLS='HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Control\Class\{4D36E97B-E325-11CE-BFC1-08002BE10318}'
fav() { printf 'cd %s\nls\n' '\ControlSet001\Control\Class\{4D36E97B-E325-11CE-BFC1-08002BE10318}\0002\PersistentTargets' | hivexsh "$H" 2>/dev/null | tr -d '\r' | sort | tr '\n' ' '; }
isc() { # NAME MACHINE: one run on a fresh tree
  win "$1" 20348; : > "$T/log"; REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'; printf '[%s]\r\n\r\n' "${CLS%\\*\\*}" "${CLS%\\*}"; for k in '' '\0000' '\0002' '\0002\PersistentTargets' '\0002\PersistentTargets\iqn.2020-01.test:files#0x8D3FA02B0195DD01' '\0002\PersistentTargets\iqn.2020-01.test:files#0x8D3FA02B0195DD01\LoginTarget' '\0002\PersistentTargets\iqn.2020-01.test:files#0x9E4FA02B0195DD01' '\0002\PersistentTargets\iqn.2020-01.test:files2#0xC1EBAF2B0195DD01'; do printf '[%s%s]\r\n\r\n' "$CLS" "$k"; done; } > "$T/i.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/i.reg" 2>"$T/err" || fail "$1: targets seed: $(cat "$T/err")"
  printf '%s\n' "$2" > "$T/isc.json"
  JOB=$T/isc.json win_iscsi "$H" ControlSet001 "$REG"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/err" || fail "$1: merge: $(cat "$T/err")"
}
isc i1 '{"machine":{"disks":[{"name":"PhysicalDrive0"},{"name":"PhysicalDrive1"}],"iscsi":[{"target":"iqn.2020-01.test:files","luns":[["PhysicalDrive1"]],"auto":true},{"target":"iqn.2020-01.test:files2","luns":[["PhysicalDrive2"]],"auto":true}]}}'
is "$(fav)" "iqn.2020-01.test:files2#0xC1EBAF2B0195DD01 " "a target whose disks were copied leaves the list with all its sessions, one whose disks were not stays"
is "$ISCSI_OUT" 1 "and that is counted as a change"
grep -q 'iscsi msg=no longer signs in to iqn.2020-01.test:files (' "$T/log" && grep -q 'iscsi msg=still signs in to iqn.2020-01.test:files2 by itself' "$T/log" && ok "the record says both" || fail "record: $(grep -i iscsi "$T/log" | head -3)"
isc i2 '{"machine":{"disks":[{"name":"PhysicalDrive0"},{"name":"PhysicalDrive1"}],"iscsi":[{"luns":[["PhysicalDrive1"]],"auto":true},{"target":"iqn.2020-01.test:gone","luns":[["PhysicalDrive1"]]}]}}'
[ -z "$ISCSI_OUT" ] && [ "$(fav | wc -w | tr -d ' ')" = 3 ] && [ ! -s "$T/log" ] && ok "disks whose target is not known, or that was signed in to by hand: nothing is changed, nothing said" || fail "no name: $(fav)"
[ "$(grep -c '^  win_iscsi "\$hive" "\$cs" "\$reg"' "$FIN")" = 1 ] && [ "$(grep -n '^  win_iscsi "\$hive"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "the adaptation calls it" || fail "win_iscsi is not called"

# 12. The drivers of a real processor, in a Windows before Vista on a virtual one.
echo "flags : fpu hypervisor sse2" > "$T/virtual"
sta() { hivexget "$H" "\\ControlSet001\\Services\\$1" "${2:-Start}" 2>/dev/null | tr -d '\r'; }
# seed NAME BUILD: a laptop's Windows that had an AMD board before.
seed() {
  win "$1" "$2"
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'
    regchain 'HKEY_LOCAL_MACHINE\SYSTEM' ControlSet001 Enum ACPI
    while read -r dev guid service; do
      regchain 'HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Enum\ACPI' "$dev"
      printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Enum\\ACPI\\%s\\_0]\r\n"ClassGUID"="%s"\r\n"Service"="%s"\r\n\r\n' "$dev" "$guid" "$service"
    done <<'DEVICES'
GenuineIntel_-_x86_Family_6_Model_13_Stepping_8 {50127DC3-0F36-415E-A6CC-4CB3BE910B65} intelppm
AuthenticAMD_-_x86_Family_15_Model_47_Stepping_2 {50127dc3-0f36-415e-a6cc-4cb3be910b65} AmdK8
PNP0C0A {72631E54-78A4-11D0-BCF7-00AA00B7B32A} CmBatt
DEVICES
    for service in intelppm:1 AmdK8:1 CmBatt:3; do
      printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Services\\%s]\r\n"Type"=dword:00000001\r\n"Start"=dword:0000000%s\r\n"Group"="Extended Base"\r\n\r\n' "${service%:*}" "${service#*:}"
    done
  } > "$T/e.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/e.reg" 2>"$T/err" || fail "$1: seed of the processors: $(cat "$T/err")"
}
CPUINFO=$T/virtual; OPT=([quiet_new_hardware]=0 [usb_pointer_off]=0)
seed cpu 2600; run
is "$(sta intelppm) $(sta AmdK8) $(sta Processor)" "4 4 4" "every driver of a processor it knew is off, and the one Windows takes for a new one"
is "$(sta intelppm Type) $(sta intelppm Group)" "1 Extended Base" "their other values stay"
is "$(sta CmBatt)" 3 "another ACPI device's driver is left alone"
has 'Their Start value before: Intelppm (1), Processor (not there), AmdK8 (1).' "$T/log" "the record has the way back"
has '##hcimig step=registry status=fact key=processor_drivers msg=off (Start=4), before: Intelppm (1), Processor (not there), AmdK8 (1)' "$T/log" "a fact line for the bundle"
is "$WARNINGS" 0 "no warning"
[ "$(printf '%s\n' "$HWC" | grep -c '^call :cpu$')" = 1 ] && ! printf '%s\n' "$HWC" | grep -qx 'call :scan\|call :pointer' && ok "the first start looks at them, and at nothing that was switched off" || fail "calls: $(printf '%s\n' "$HWC" | grep '^call')"
C=$(printf '%s\n' "$HWC" | sed -n '/^:cpu$/,/^:scan$/p')
case "$C" in *'call :cpuoff Intelppm'*'call :cpuoff Processor'*'/v ClassGUID 2>nul | findstr /i /c:"{50127DC3-0F36-415E-A6CC-4CB3BE910B65}" >nul || goto :eof'*'call :cpuoff "%%S"'*) ok "it looks for the two names and for what the processor of the new VM got" ;; *) fail "processor lines: $C" ;; esac
[ "$(printf '%s\n' "$C" | grep -n 'if not defined ST goto :eof\|=="0x4" goto :eof\|^reg add ' | cut -d: -f2- | cut -c1-14 | tr '\n' '|')" = 'if not defined|if "%ST%"=="0x|reg add "HKLM\|' ] && ok "a driver that is not there or is off already is left alone" || fail "order: $C"
printf '%s\n' "$C" | grep -q 'reg delete\|sc ' && fail "it deletes or stops something" || ok "nothing is deleted"
seed again 3790; sed -i 's/"Start"=dword:00000001/"Start"=dword:00000004/' "$T/e.reg"; hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/e.reg"; run
has 'before: Intelppm (4), Processor (not there), AmdK8 (4).' "$T/log" "off already: said as it is"
is "$(sta Processor)" 4 "and the one Windows would take instead is off too"
seed vista 6002; run
is "$(sta intelppm) $(sta AmdK8) $(sta Processor)" "1 1 " "Vista / Server 2008 and later: left alone"
[ -z "$HW_CPU" ] && [ -z "$FIRSTBOOT_PLACED" ] && ok "and nothing is placed" || fail "placed on Vista"
CPUINFO=/dev/null; seed real 3790; run
is "$(sta intelppm) $(sta AmdK8) $(sta Processor)" "1 1 " "a new machine that is a real one keeps them"

# 13. A Windows that must not start without its own hypervisor.
# must NAME VALUE: Mandatory is VALUE ("" = the key is there without it); what else
# is set for these functions has to stay.
must() {
  win "$1" 26100
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'; regchain 'HKEY_LOCAL_MACHINE\SYSTEM' ControlSet001 Control DeviceGuard
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet001\\Control\\DeviceGuard]\r\n"EnableVirtualizationBasedSecurity"=dword:00000001\r\n'
    [ -z "$2" ] || printf '"Mandatory"=dword:0000000%s\r\n' "$2"; printf '\r\n'; } > "$T/g.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$T/g.reg" 2>"$T/err" || fail "$1: seed: $(cat "$T/err")"
  : > "$T/log"; REG=$T/out.reg; printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REG"
  win_vbs_must "$H" ControlSet001 "$REG"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$H" "$REG" 2>"$T/err" || fail "$1: the line does not merge: $(cat "$T/err")"
}
dg() { hivexget "$H" '\ControlSet001\Control\DeviceGuard' "$1" 2>/dev/null | tr -d '\r'; }
CPUINFO=$T/virtual; must vbs 1
is "$(dg Mandatory) $(dg EnableVirtualizationBasedSecurity) $VBS_OUT" "0 1 1" "it may start without, and nothing else of these settings changes"
has '##hcimig step=registry status=fact key=vbs_mandatory msg=0, before: 1' "$T/log" "a fact line for the bundle"
has 'Undo: the value back to 1' "$T/log" "the record has the way back"
must vbs0 0; is "$(dg Mandatory)$VBS_OUT$(cat "$T/log")" 0 "one that may start without already: nothing done, nothing said"
must vbsno ""; is "$(dg Mandatory)$VBS_OUT$(cat "$T/log")" "" "one that says nothing about it: the same"
echo "flags : fpu vmx hypervisor" > "$T/nested"; CPUINFO=$T/nested; must vbsnest 1
is "$(dg Mandatory)$VBS_OUT" 1 "a new VM with nested virtualization keeps the setting"
CPUINFO=/dev/null; must vbsreal 1
is "$(dg Mandatory)$VBS_OUT" 1 "a new machine that is a real one keeps it too"
[ "$(grep -n '^  win_vbs_must "\$hive"' "$FIN" | cut -d: -f1)" -lt "$(grep -n 'hive_merge "\$hive" SYSTEM "\$reg"' "$FIN" | head -1 | cut -d: -f1)" ] && ok "the adaptation calls it before the registry is written" || fail "win_vbs_must is not called in time"
[ "$(grep -n '^  win_cpu_drivers "\$P"' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^  firstboot_windows "\$P"' "$FIN" | cut -d: -f1)" ] && ok "the adaptation calls it before the one-time service is written" || fail "win_cpu_drivers is not called in time"
OPT=()

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
