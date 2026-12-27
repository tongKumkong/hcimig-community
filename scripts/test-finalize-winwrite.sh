#!/bin/sh
# Test how finalize.sh writes onto the volume of a copied Windows (the block
# between "# BEGIN winwrite" and "# END winwrite", and all of fix_windows)
# in a container, with the hcimig program built from this tree:
#   scripts/test-finalize-winwrite.sh
# The registry files and their logs are made on the spot, as a running
# Windows leaves them; small file systems in memory stand in for a volume
# that is full.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  work=$(mktemp -d "$HOME/.cache/hcimig-winwrite.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  docker run --rm -m 2500m --cpus 2 -v "$root":/src:ro -v hcimig-gocache:/root/.cache -v "$work":/out -w /src \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "${HCIMIG_GO_IMAGE:-golang:alpine}" go build -o /out/hcimig ./cmd/hcimig
  docker run --rm -m 1500m --cpus 2 -v "$root":/src:ro -v "$work":/t:ro --tmpfs /small:size=40m --tmpfs /full:size=64m \
    "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-winwrite.sh --inside
  exit
fi
need="jq hivexget hivexregedit python3"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=${HCIMIG_TEST_FIN:-/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh}
T=$(mktemp -d /tmp/winwrite.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0; WARNINGS=0; CUR=detect
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
has()  { grep -qF -- "$1" "$T/log" && ok "$2" || fail "$2 (the log: $(cat "$T/log"))"; }
lacks() { grep -qF -- "$1" "$T/log" && fail "$2 (the log: $(cat "$T/log"))" || ok "$2"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
mark() { echo "mark $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
label_like() { :; }
for f in ci edit_inplace win_os_line win_sds_gaps win_count_on umount_windows win_journal win_journal_try ntfs3_said win_left_open fix_windows; do eval "$(sed -n "/^$f() {/,/^}/p" "$FIN")"; done
for b in winwrite agent-cleanup winvirtio guesttools oldtools cardaddrs winnet guestaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
HCIMIG_BIN=/t/hcimig; WIN_JOURNAL=""; WIN_OPEN=""
type hive_merge fix_windows >/dev/null 2>&1 && ok "the blocks load on their own" || { fail "a block was not found"; exit 1; }

sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"
mkhive() { # file name reg-lines...
  local f=$1 name=$2; shift 2
  python3 "$T/mkhive.py" "$f" && change "$f" "$name" "$@"
}
change() { # file name reg-lines...: as hivex writes them
  local f=$1 name=$2; shift 2
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n'; printf '%b' "$@"; } > "$T/seed.reg"
  hivexregedit --merge --prefix "HKEY_LOCAL_MACHINE\\$name" "$f" "$T/seed.reg"
}
# running HIVE AFTER new|old: HIVE as a running Windows has it on its disk when
# what makes it AFTER is in its log only.
cat > "$T/running.py" <<'PY'
import struct, sys
M = 0xffffffff
rol = lambda v, n: ((v << n) | (v >> (32 - n))) & M
def marvin(b):
    lo, hi = 0x7A4E55C5, 0x82EF4D88
    for w in list(struct.unpack('<%dI' % (len(b) // 4), b)) + [0x80, 0]:
        lo = (lo + w) & M; hi ^= lo; lo = rol(lo, 20); lo = (lo + hi) & M; hi = rol(hi, 9)
        hi ^= lo; lo = rol(lo, 27); lo = (lo + hi) & M; hi = rol(hi, 19)
    return hi << 32 | lo
def seal(b, one, two):
    struct.pack_into('<II', b, 4, one, two)
    c = 0
    for i in range(0, 508, 4): c ^= struct.unpack_from('<I', b, i)[0]
    struct.pack_into('<I', b, 508, c)
path, after, kind = sys.argv[1:4]
b = bytearray(open(path, 'rb').read()); a = open(after, 'rb').read()
n = struct.unpack_from('<I', b, 4)[0]
size = struct.unpack_from('<I', a, 40)[0]
pages = [o for o in range(0, size, 4096) if a[4096 + o:8192 + o] != b[4096 + o:8192 + o]]
head = bytearray(b[:512])
if kind == 'new':
    struct.pack_into('<I', head, 28, 6); seal(head, n, n)
    e = bytearray(struct.pack('<4sIIIII16x', b'HvLE', 0, 0, n, size, len(pages)))
    for o in pages: e += struct.pack('<II', o, 4096)
    for o in pages: e += a[4096 + o:8192 + o]
    e += bytes(-len(e) % 512)
    struct.pack_into('<I', e, 4, len(e))
    struct.pack_into('<Q', e, 24, marvin(bytes(e[40:]))); struct.pack_into('<Q', e, 32, marvin(bytes(e[:32])))
    log = head + e
else: # the hive had to have its size already
    struct.pack_into('<I', head, 28, 1); struct.pack_into('<I', b, 40, size); struct.pack_into('<I', head, 40, size)
    b += bytes(4096 + size - len(b)); seal(head, n + 1, n + 1)
    bits = bytearray(size // 4096)
    for o in pages: bits[o // 4096] = 0xff
    log = head + b'DIRT' + bits; log += bytes(-len(log) % 512)
    for o in pages: log += a[4096 + o:8192 + o]
seal(b, n + 1, n)
open(path, 'wb').write(b); open(path + '.LOG1', 'wb').write(log); open(path + '.LOG2', 'wb').close()
PY
running() { python3 "$T/running.py" "$@" || fail "the hive of a running Windows could not be made"; }
val() { hivexget "$1" "$2" "$3" 2>/dev/null | tr -d '\r'; }
nums() { od -An -tu4 -j4 -N8 "$1" | tr -s ' ' ' ' | sed 's/^ //'; }
S='HKEY_LOCAL_MACHINE\\SYSTEM'; W='HKEY_LOCAL_MACHINE\\SOFTWARE'
K() { local r=$1 k p; shift; k=$r; for p in "$@"; do k="$k\\\\$p"; printf '[%s]\\r\\n\\r\\n' "$k"; done; }
printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\Ours]\r\n"Added"="by hcimig"\r\n\r\n' > "$T/ours.reg"

# --------------------------------------------- 1. what is only in the log
for kind in new old; do
  : > "$T/log"; D=$T/$kind; mkdir -p "$D"
  mkhive "$D/SYSTEM" SYSTEM "$(K "$S" App)[$S\\\\App]\r\n\"Port\"=\"80\"\r\n\r\n"
  cp "$D/SYSTEM" "$T/after"; change "$T/after" SYSTEM "[$S\\\\App]\r\n\"Port\"=\"8443\"\r\n\r\n"
  is "$(val "$D/SYSTEM" '\App' Port)" 80 "$kind log: the file alone has the old setting"
  running "$D/SYSTEM" "$T/after" $kind
  hive_merge "$D/SYSTEM" SYSTEM "$T/ours.reg" && ok "$kind log: the registry is changed" || fail "$kind log: $HIVE_WHY"
  is "$(val "$D/SYSTEM" '\App' Port)" 8443 "$kind log: the setting Windows had only in its log is there"
  is "$(val "$D/SYSTEM" '\Ours' Added)" "by hcimig" "$kind log: and so is hcimig's"
  has "registry SYSTEM: the copy was made while Windows ran" "$kind log: the record says so"
  lacks WARN "$kind log: nobody has to do anything"
  is "$(nums "$D/SYSTEM" | awk '{print ($1 == $2)}')" 1 "$kind log: the file is marked as complete"
  : > "$T/log"; hive_settle "$D/SYSTEM" SYSTEM; is "$(cat "$T/log")" "" "$kind log: it is taken over once"
done

# --------------------------------------------- 2. a log that cannot be used
: > "$T/log"; D=$T/lost; mkdir -p "$D"
mkhive "$D/SYSTEM" SYSTEM "$(K "$S" App)[$S\\\\App]\r\n\"Port\"=\"80\"\r\n\r\n"
cp "$D/SYSTEM" "$T/after"; change "$T/after" SYSTEM "[$S\\\\App]\r\n\"Port\"=\"8443\"\r\n\r\n"
running "$D/SYSTEM" "$T/after" new
printf 'XX' | dd of="$D/SYSTEM.LOG1" bs=1 seek=700 conv=notrunc 2>/dev/null
cp "$D/SYSTEM" "$T/was"
hive_settle "$D/SYSTEM" SYSTEM; cmp -s "$D/SYSTEM" "$T/was" && ok "bad log: a file nothing is written into stays Windows' own" || fail "bad log: the file was changed"
is "$(cat "$T/log")" "" "bad log: nothing is said before something is written"
hive_merge "$D/SYSTEM" SYSTEM "$T/ours.reg" && ok "bad log: the registry is changed all the same" || fail "bad log: $HIVE_WHY"
is "$(val "$D/SYSTEM" '\App' Port)/$(val "$D/SYSTEM" '\Ours' Added)" "80/by hcimig" "bad log: the last change is missing"
has "WARN: Windows: the copy was made while Windows ran, and the last changes" "bad log: that is said, with what to do"

# --------------------------------------------- 3. no room on the volume
: > "$T/log"; D=/small; mkhive "$D/SYSTEM" SYSTEM "$(K "$S" App)"
head -c $((65536 - $(stat -c %s "$D/SYSTEM"))) /dev/zero >> "$D/SYSTEM"   # Windows gives it room ahead
cp "$D/SYSTEM" "$T/was"
dd if=/dev/zero of="$D/fill" bs=1k 2>/dev/null
is "$(room_on "$D")" 0 "full volume: not a byte is free"
{ printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SYSTEM\\Big]\r\n"Blob"=hex:'; head -c 100000 /dev/zero | od -An -v -tx1 | tr -s ' \n' ',' | sed 's/^,//; s/,$//'; printf '\r\n\r\n'; } > "$T/big.reg"
hive_merge "$D/SYSTEM" SYSTEM "$T/big.reg" && fail "full volume: a file that does not fit was called written" || ok "full volume: what does not fit is refused ($HIVE_WHY)"
cmp -s "$D/SYSTEM" "$T/was" && ok "full volume: the registry is what it was, to the byte" || fail "full volume: the registry was damaged"
hive_merge "$D/SYSTEM" SYSTEM "$T/ours.reg" && ok "full volume: a change that needs no new room is made" || fail "full volume: $HIVE_WHY"
is "$(val "$D/SYSTEM" '\Ours' Added)" "by hcimig" "full volume: and it is there"

# A disk that fails in the middle of the write: this Windows does not start,
# whatever else went well, and the cutover has to wait before the source goes.
: > "$T/log"; D=$T/broken; mkdir -p "$D"; mkhive "$D/SYSTEM" SYSTEM "$(K "$S" App)"
printf '#!/bin/sh\n[ "$2" != put ] || { echo "an error of the disk"; exit 2; }\nexec %s "$@"\n' "$HCIMIG_BIN" > "$T/failing"; chmod +x "$T/failing"
eval "$(sed -n '/^# BEGIN starts/,/^# END starts/p' "$FIN")"
FOUND_OS=1; starts_is yes; starts_result
is "$(cat "$T/log")" "[finalize] RESULT starts=yes" "a Windows that was written whole starts"
HCIMIG_BIN=$T/failing hive_merge "$D/SYSTEM" SYSTEM "$T/ours.reg" && fail "failing disk: called written" || ok "failing disk: the change is not called made"
has "this Windows will not start. Make the final copy again" "failing disk: said, with what to do"
starts_is yes; starts_result
has "RESULT starts=no|the registry file SYSTEM of its Windows was damaged" "failing disk: and the cutover waits for a person"
WIN_DAMAGED=""

# --------------------------------------------- 4. the whole adaptation
# volume ROOT: a Windows Server 2022 that was running; its last change of each
# registry file is only in the log.
volume() {
  local c=$1/Windows/System32/config
  mkdir -p "$c" "$1/Windows/System32/drivers" "$1/Windows/System32/WindowsPowerShell/v1.0" "$1/Windows/SysWOW64" "$1/Windows/Temp"
  : > "$1/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
  mkhive "$c/SYSTEM" SYSTEM "$(K "$S" Select)[$S\\\\Select]\r\n\"Current\"=dword:00000001\r\n\r\n$(K "$S" ControlSet001 Services storahci)[$S\\\\ControlSet001\\\\Services\\\\storahci]\r\n\"Start\"=dword:00000003\r\n\r\n$(K "$S" DriverDatabase DriverInfFiles)$(K "$S" App)[$S\\\\App]\r\n\"Port\"=\"80\"\r\n\r\n"
  cp "$c/SYSTEM" "$T/after"; change "$T/after" SYSTEM "[$S\\\\App]\r\n\"Port\"=\"8443\"\r\n\r\n"; running "$c/SYSTEM" "$T/after" new
  mkhive "$c/SOFTWARE" SOFTWARE "$(K "$W" Microsoft 'Windows NT' CurrentVersion)[$W\\\\Microsoft\\\\Windows NT\\\\CurrentVersion]\r\n\"CurrentVersion\"=\"6.3\"\r\n\"CurrentMajorVersionNumber\"=dword:0000000a\r\n\"CurrentBuildNumber\"=\"20348\"\r\n\"ProductName\"=\"Windows Server 2022 Standard\"\r\n\r\n$(K "$W" Microsoft Windows CurrentVersion)[$W\\\\Microsoft\\\\Windows\\\\CurrentVersion]\r\n\"ProgramFilesDir\"=\"C:\\\\\\\\Program Files\"\r\n\r\n"
  cp "$c/SOFTWARE" "$T/after"; change "$T/after" SOFTWARE "$(K "$W" Vendor)[$W\\\\Vendor]\r\n\"Licence\"=\"new\"\r\n\r\n"; running "$c/SOFTWARE" "$T/after" new
}
TOOLS=$T/tools
for d in viostor vioscsi netkvm balloon; do mkdir -p "$TOOLS/$d/Win10/amd64"; for e in sys inf cat; do echo "$d $e" > "$TOOLS/$d/Win10/amd64/$d.$e"; done; done
echo exe > "$TOOLS/VMOptimizationTools.exe"
# NTFS3=no: the kernel's driver refuses the volume; TRY=no: the layer over it (/dev/dm-7);
# LAYER=no: no layer can be made
mount() { # -t TYPE -o OPTIONS DEVICE DIR
  local on="" no=${NTFS3:-}; [ "$5" != /dev/dm-7 ] || { on=" on the layer"; no=${TRY:-}; }
  echo "mount $2$on" >> "$T/log"; [ "$2" != ntfs3 ] || [ "$no" != no ] || { printf 'mount: %s: wrong fs type, bad option, bad superblock on %s, missing codepage or helper program, or other error.\n       dmesg(1) may have more information after failed mount system call.\n' "$6" "$5"; return 32; }; [ -n "$on" ] || echo "$2" > "$T/mounted"
}
umount() { echo umount >> "$T/log"; }; blockdev() { [ "$1" != --getsz ] || echo 2048; }; pgrep() { return 1; }
losetup() { echo "losetup $1" >> "$T/log"; [ "$1" = -d ] || echo /dev/loop7; }
dmsetup() { echo "dmsetup $1${5:+ $5}" >> "$T/log"; case "$1" in create) [ "${LAYER:-}" != no ] ;; info) echo "  7" ;; esac; }
dmesg() { # the boot image's kernel, of a volume that was caught at work
  printf '[  140.5] %s\n' 'ntfs3(dm-7): the first of three' 'ntfs3(dm-7): Mark volume as dirty due to NTFS errors' 'ntfs3(dm-7): volume is dirty and "force" flag is not set!' 'none: a disk' 'ntfs3(none): volume is dirty and "force" flag is not set!'
}
SAID() { echo "wrong fs type, bad option, bad superblock on $1, missing codepage or helper program, or other error."; }
# The volume is none here: "ntfs-sds" answers what $T/rights says (a real volume:
# test-ntfs3-descriptors.sh), "ntfs-journal" what $T/journal says (real ones:
# internal/source/ntfsjournal_test.go), with --mark what $T/mark says.
cat > "$T/hcimig" <<EOF
#!/bin/bash
case "\$1" in ntfs-sds) f=rights ;; ntfs-journal) f=journal; [ "\$2" != --mark ] || f=mark ;; *) exec $HCIMIG_BIN "\$@" ;; esac
echo "\$*" >> $T/log; cat $T/\$f; [ ! -e $T/\$f-fail ]
EOF
chmod +x "$T/hcimig"; HCIMIG_BIN=$T/hcimig; echo "nothing to do: 2301 entries, 2301 in the second copy" > "$T/rights"
echo "nothing to do: Windows has closed the volume" > "$T/journal"; M="marked: Windows counts its changes on from 1b776cf"; echo "$M" > "$T/mark"
ntfsfix() { echo "ntfsfix $*" >> "$T/log"; }
adapt() { # ROOT
  P=$1; : > "$T/log"; ADAPT=${ADAPT_IS:-1}; WINDOWS_DONE=0; VIRTIO_OK=0; AS_IS_LEFT=0; HCIMIG_TOOLS_DIR=$TOOLS
  WIN_OPEN=""; rm -f "$T/mounted"
  fix_windows /dev/none >> "$T/log" 2>&1
  C=$P/Windows/System32/config
}
R=$T/win; volume "$R"; cp "$R/Windows/System32/config/SYSTEM" "$T/primary"; adapt "$R"
is "$(val "$C/SYSTEM" '\ControlSet001\Services\viostor' Start)" 0 "adaptation: the VirtIO disk driver is in the registry"
is "$(val "$C/SYSTEM" '\App' Port)" 8443 "adaptation: SYSTEM keeps what was only in its log"
is "$(val "$C/SOFTWARE" '\Vendor' Licence)" new "adaptation: SOFTWARE keeps what was only in its log"
case "$(val "$C/SOFTWARE" '\Microsoft\Windows\CurrentVersion' DevicePath)" in *hcimig-virtio*) ok "adaptation: and has the way to the drivers" ;; *) fail "DevicePath is missing" ;; esac
is "$(val "$C/SYSTEM.hcimig-bak" '\App' Port)/$(val "$C/SYSTEM.hcimig-bak" '\ControlSet001\Services\storahci' Start)" 8443/3 "adaptation: the copy beside it is the registry without hcimig's changes, complete"
lacks WARN "adaptation: no warning"
is "$(ls "$C" | tr '\n' ' ')" "SOFTWARE SOFTWARE.LOG1 SOFTWARE.LOG2 SYSTEM SYSTEM.LOG1 SYSTEM.LOG2 SYSTEM.hcimig-bak " "adaptation: no work file is left"

is "$(cat "$T/mounted")" ntfs3 "adaptation: by the kernel's driver"; lacks ntfsfix "adaptation: and no check of the volume is asked for"
is "$(grep -m 2 '^mount\|^ntfs-journal' "$T/log" | tr '\n' ',')" "ntfs-journal /dev/none,mount ntfs3," "adaptation: the journal of the volume is looked at before a driver opens it"
lacks "fact mount journal" "adaptation: Windows had closed the volume, and nothing is said of its journal"
is "$(tail -n 5 "$T/log" | sed 's/ok .*/ok/' | tr '\n' ',')" "umount,ntfs-sds /dev/none,ntfs-journal --mark /dev/none,fact unmount journal $M,mark unmount ok," "adaptation: the list of access rights is looked at once the volume is unmounted (it was right, and nothing is said), then the journal is marked"

RUN=$(tr -d '\r' < "$P/Windows/Temp/hcimig-firstboot/hcimig-run.cmd")
is "$(val "$C/SYSTEM" '\ControlSet001\Control\CrashControl' AutoReboot)" 0 "a stop at the first start stays on the screen"
is "$(printf '%s\n' "$RUN" | sed -n '/^:remove$/{n;p;q}')" 'reg delete "HKLM\SYSTEM\CurrentControlSet\Control\CrashControl" /v AutoReboot /f >> "%LOG%" 2>&1' "the source had no such value: the end of the first start takes it away again"
for old in 1 0; do
  R=$T/crash$old; volume "$R"; rm -f "$R/Windows/System32/config/SYSTEM.LOG1"
  change "$R/Windows/System32/config/SYSTEM" SYSTEM "$(K "$S" ControlSet001 Control CrashControl)[$S\\\\ControlSet001\\\\Control\\\\CrashControl]\r\n\"AutoReboot\"=dword:0000000$old\r\n\r\n"
  adapt "$R"; is "$(val "$C/SYSTEM" '\ControlSet001\Control\CrashControl' AutoReboot)" 0 "the source had $old: off for the first start"
  is "$(grep -c "AutoReboot /t REG_DWORD /d $old /f" "$P/Windows/Temp/hcimig-firstboot/hcimig-run.cmd")" "$old" "the source had $old: $([ $old = 1 ] && echo "put back at its end" || echo "nothing to put back")"
done

# The adaptation once more on the same disks, and no first start has ended in between (a start
# from the last copy that is given again): what the first run changed is not the source's.
for had in 'AutoReboot 1 SanPolicy 2' '' ended late; do
  R=$T/again; rm -rf "$R"; volume "$R"; rm -f "$R/Windows/System32/config/SYSTEM.LOG1"; NDISK=3; set -- $had
  [ $# != 4 ] || change "$R/Windows/System32/config/SYSTEM" SYSTEM "$(K "$S" ControlSet001 Control CrashControl)[$S\\\\ControlSet001\\\\Control\\\\CrashControl]\r\n\"$1\"=dword:0000000$2\r\n\r\n$(K "$S" ControlSet001 Services partmgr Parameters)[$S\\\\ControlSet001\\\\Services\\\\partmgr\\\\Parameters]\r\n\"$3\"=dword:0000000$4\r\n\r\n"
  adapt "$R"
  if [ "$had" = ended ]; then # the first start did, and the owner has set both since
    change "$C/SYSTEM" SYSTEM "[-$S\\\\ControlSet001\\\\Services\\\\hcimig-vmtools]\r\n\r\n[$S\\\\ControlSet001\\\\Control\\\\CrashControl]\r\n\"AutoReboot\"=dword:00000001\r\n\r\n[$S\\\\ControlSet001\\\\Services\\\\partmgr\\\\Parameters]\r\n\"SanPolicy\"=dword:00000003\r\n\r\n"; set -- AutoReboot 1 SanPolicy 3
  fi
  [ "$had" != late ] || echo late > "$P/Windows/Temp/hcimig-firstboot/hcimig-late.flag" # it did, and only its reports go on
  adapt "$R"; F=$P/Windows/Temp/hcimig-firstboot; what="once more on the same disks (${had:-the source had neither})"
  [ $# = 4 ] && a="add ... /v AutoReboot /t REG_DWORD /d $2 /f" b="add ... /v SanPolicy /t REG_DWORD /d $4 /f" || { a="delete ... /v AutoReboot /f"; b="delete ... /v SanPolicy /f"; }
  is "$(tr -d '\r' < "$F/hcimig-run.cmd" | sed -n 's/^reg \([a-z]*\) "[^"]*" \(.*AutoReboot.*\) >>.*/\1 ... \2/p')" "$a" "$what: the first start still puts the automatic restart back"
  is "$(tr -d '\r' < "$F/hcimig-disks.cmd" | sed -n 's/^reg \([a-z]*\) "[^"]*" \(.*SanPolicy.*\) >>.*/\1 ... \2/p')" "$b" "$what: and the new-disk policy"
  is "$(val "$C/SYSTEM" '\ControlSet001\Control\CrashControl' AutoReboot)/$(val "$C/SYSTEM" '\ControlSet001\Services\partmgr\Parameters' SanPolicy)" 0/1 "$what: for the first start they are as hcimig needs them"
  case "$had" in ended|late) a=0 b="as it is now" ;; *) a=3 b="without hcimig's changes" ;; esac
  is "$(val "$C/SYSTEM.hcimig-bak" '\ControlSet001\Services\storahci' Start)" $a "$what: the copy beside the registry file is the registry $b"
done
unset NDISK

# A copy that is not of one moment (read while Windows ran, its source gone since) can have a registry
# file of pieces that do not belong together: this Windows does not start, whatever else goes well.
hurt() { printf cut! | dd of="$1" bs=1 seek=4096 conv=notrunc 2>/dev/null; }
verdict() { STARTS=""; starts_windows /dev/none; starts_result; }
R=$T/hurt; volume "$R"; adapt "$R"; hurt "$C/SYSTEM"; adapt "$R"; verdict
has "WARN: Windows: the registry file SYSTEM in this copy is damaged (the registry file is damaged: no bin begins at 0x1000)" "a damaged SYSTEM: said"
has "RESULT starts=no|the registry file SYSTEM of the Windows on /dev/none is damaged in this copy: make the final copy again" "a damaged SYSTEM: and the cutover waits for a person"
lacks DHCP "a damaged SYSTEM: nothing is said of settings that could not be read"
is "$(val "$C/SYSTEM.hcimig-bak" '\ControlSet001\Services\storahci' Start)" 3 "a damaged SYSTEM: the copy beside it, from an earlier adaptation, stays"
R=$T/hurt2; volume "$R"; rm -f "$R/Windows/System32/config/SOFTWARE.LOG1"; hurt "$R/Windows/System32/config/SOFTWARE"; adapt "$R"; verdict
has "WARN: Windows: the registry file SOFTWARE in this copy is damaged" "a damaged SOFTWARE: said"
has "RESULT starts=no|the registry file SOFTWARE of the Windows on /dev/none is damaged in this copy" "a damaged SOFTWARE: and the cutover waits, too"
is "$(val "$C/SYSTEM" '\ControlSet001\Services\viostor' Start)" 0 "a damaged SOFTWARE: what goes into SYSTEM is there all the same"
R=$T/whole; volume "$R"; starts_windows /dev/none; adapt "$R"; starts_windows /dev/none; starts_result
has "RESULT starts=yes" "and beside one like that, a Windows that is whole starts"
R=$T/hurt3; volume "$R"; hurt "$R/Windows/System32/config/SOFTWARE"; hurt "$R/Windows/System32/config/SYSTEM"; adapt "$R"
is "$WIN_TORN/$(grep -c WARN "$T/log")" SYSTEM/1 "both damaged: said once"
D=$T/killed; mkdir -p "$D"; mkhive "$D/SYSTEM" SYSTEM "$(K "$S" App)"; hurt "$D/SYSTEM"; WIN_TORN=""; : > "$T/log"
printf '#!/bin/sh\n[ "$2" != check ] || exit 137\nexec %s "$@"\n' "$HCIMIG_BIN" > "$T/failing"; HCIMIG_BIN=$T/failing hive_settle "$D/SYSTEM" SYSTEM
is "$WIN_TORN$(cat "$T/log")" "" "a file that could not be looked at (no memory) is not called damaged"

# An address that was changed in the last hour is only in the log: that one the new VM will have, so
# that one is looked for on the network before it starts.
R=$T/moved; volume "$R"; c=$R/Windows/System32/config; I=Tcpip\\\\Parameters\\\\Interfaces\\\\{11111111-2222-3333-4444-555555555555}
fixed() { printf '[%s]\\r\\n"EnableDHCP"=dword:00000000\\r\\n"IPAddress"=hex(7):%s\\r\\n\\r\\n' "$S\\\\ControlSet001\\\\Services\\\\$I" "$(python3 -c 'import sys; print(",".join("%02x" % b for b in (sys.argv[1] + "\0\0").encode("utf-16-le")), end="")' "$1")"; }
for a in 1 0; do
  rm -f "$c"/SYSTEM*; mkhive "$c/SYSTEM" SYSTEM "$(K "$S" Select)[$S\\\\Select]\r\n\"Current\"=dword:00000001\r\n\r\n$(K "$S" ControlSet001 Services Tcpip Parameters Interfaces '{11111111-2222-3333-4444-555555555555}')$(fixed 192.0.2.10)"
  cp "$c/SYSTEM" "$T/after"; change "$T/after" SYSTEM "$(fixed 192.0.2.99)"; running "$c/SYSTEM" "$T/after" new
  GUEST_ADDRS=""; ADAPT_IS=$a adapt "$R"; is "$GUEST_ADDRS" 192.0.2.99 "adapt=$a: the address that is only in the log is the one that is looked for"
  [ -e /tmp/hcimig-work.hiv ] && fail "adapt=$a: a work file is left" || ok "adapt=$a: and no work file is left"
done

# A Windows with the drivers of XenServer or XCP-ng.
multi() { python3 -c 'import sys; print(",".join("%02x" % b for b in ("".join(a + "\0" for a in sys.argv[1:]) + "\0").encode("utf-16-le")), end="")' "$@"; }
IDE='{4D36E96A-E325-11CE-BFC1-08002BE10318}'; SYS='{4D36E97D-E325-11CE-BFC1-08002BE10318}'; DSK='{4D36E967-E325-11CE-BFC1-08002BE10318}'
xen() { # ROOT: with the two lists, one of them shared with another product
  volume "$1"; rm -f "$1/Windows/System32/config/SYSTEM.LOG1"
  change "$1/Windows/System32/config/SYSTEM" SYSTEM "$(K "$S" ControlSet001 Control Class "$IDE")[$S\\\\ControlSet001\\\\Control\\\\Class\\\\$IDE]\r\n\"UpperFilters\"=hex(7):$(multi XENFILT)\r\n\r\n[$S\\\\ControlSet001\\\\Control\\\\Class\\\\$SYS]\r\n\"UpperFilters\"=hex(7):$(multi xenfilt otherflt)\r\n\r\n[$S\\\\ControlSet001\\\\Control\\\\Class\\\\$DSK]\r\n\"LowerFilters\"=hex(7):$(multi partmgr xenfilt)\r\n\r\n[$S\\\\ControlSet001\\\\Services\\\\xenbus]\r\n\"Start\"=dword:00000000\r\n\r\n[$S\\\\ControlSet001\\\\Services\\\\xennet]\r\n\"Start\"=dword:00000004\r\n\r\n"
}
R=$T/xen; xen "$R"; adapt "$R"; CL='\ControlSet001\Control\Class'
hivexget "$C/SYSTEM" "$CL\\$IDE" UpperFilters >/dev/null 2>&1 && fail "Xen: xenfilt still stands before the IDE controllers" || ok "Xen: a list that held only xenfilt is gone"
is "$(val "$C/SYSTEM" "$CL\\$SYS" UpperFilters)" otherflt "Xen: another product's filter in the same list stays"
is "$(val "$C/SYSTEM" "$CL\\$DSK" LowerFilters | grep . | tr '\n' ' ')" "partmgr xenfilt " "Xen: other classes are not touched"
is "$(val "$C/SYSTEM" '\ControlSet001\Services\xenbus' Start)/$(val "$C/SYSTEM" '\ControlSet001\Services\storahci' Start)" 4/0 "Xen: its service is disabled, Windows' own disk drivers start"
has "fact registry xen_filters taken out: UpperFilters of the class hdc: XENFILT; UpperFilters of the class System: xenfilt otherflt" "Xen: the record has what was there"
has "fact registry xen_services disabled, with the old Start value: xenbus (0)" "Xen: and the old start value, only of what was changed"
R=$T/win2; volume "$R"; adapt "$R"; lacks xen_ "no Xen: nothing of it"

# A hibernated Windows, and one that has woken up since.
for sig in HIBR hibr WAKE; do
  R=$T/$sig; volume "$R"; python3 -c 'import sys; open(sys.argv[1],"wb").write(sys.argv[2].encode()+b"\x07"*9996)' "$R/hiberfil.sys" "$sig"
  adapt "$R"; n=$(head -c 4096 "$R/hiberfil.sys" | tr -d '\0' | wc -c); m=$(tail -c +4097 "$R/hiberfil.sys" | tr -d '\7' | wc -c)/$(stat -c %s "$R/hiberfil.sys")
  if [ "$sig" = WAKE ]; then is "$n $m" "4096 0/10000" "a used-up hibernation file is not touched"; lacks hibernated "and nothing is said"
  else is "$n $m" "0 0/10000" "hibernated ($sig): the mark and its page are gone, the rest is as it was"; has "fact mount hibernated given up" "hibernated ($sig): the record says so"; lacks "WARN: Windows was hib" "and asks for nothing"; fi
done
R=$T/hibasis; volume "$R"; printf HIBR > "$R/hiberfil.sys"; ADAPT_IS=0; adapt "$R"; ADAPT_IS=1
has "fact mount hibernated given up" "hibernated, left as it is: the volume was opened for writing, so that state is given up too"

# What the kernel's driver left in the list of access rights.
R=$T/rights1; volume "$R"; echo "zeroed 8 bytes in 1 gap(s), the first at 0x187318: 2303 entries, 2303 in the second copy" > "$T/rights"; adapt "$R"
has "fact unmount access_rights /dev/none: zeroed 8 bytes in 1 gap(s), the first at 0x187318" "access rights: the record has what was written"; lacks WARN "access rights: nobody has to do anything"
echo "open /dev/none: device or resource busy" > "$T/rights"; : > "$T/rights-fail"
for ADAPT_IS in 1 0; do
  R=$T/rights-$ADAPT_IS; volume "$R"; adapt "$R"
  has "WARN: Windows volume /dev/none: its list of access rights could not be looked at after the adaptation (open /dev/none: device or resource busy)" "access rights, adapt=$ADAPT_IS: not looked at is said, with what to do"
  has "mark unmount ok" "access rights, adapt=$ADAPT_IS: and the adaptation is done all the same"
done
rm "$T/rights-fail"; ADAPT_IS=1

# A volume that Windows had not closed: a copy of a running machine without a shadow copy,
# or a machine whose power was cut.
J="applied: 502 of 502 changes were not on the disk yet, 4 taken back, 91 clusters written (version 2.0)"
echo "$J" > "$T/journal"; R=$T/open; volume "$R"; adapt "$R"
echo "open /dev/none: device or resource busy" > "$T/mark"; : > "$T/mark-fail"
has "fact mount journal $J" "journal in use: it is applied, and the record says so"; lacks WARN "journal in use, applied: nobody has to do anything"
is "$(cat "$T/mounted")" ntfs3 "journal in use, applied: then by the kernel's driver"; lacks ntfsfix "journal in use, applied: no check of the volume is asked for"
NTFS3=no; rm -rf "$R"; volume "$R"; adapt "$R"; is "$(cat "$T/mounted")" ntfs-3g "journal applied, the kernel's driver refuses all the same: the other one is used"
has "fact unmount journal not marked: open /dev/none: device or resource busy" "the mark cannot be set: the record says why"
lacks WARN "journal applied, the other driver: nothing is lost, nothing is said"
echo "change 1b2c585 of its journal (0x23): a kind of change that is not known here" > "$T/journal"; : > "$T/journal-fail"
NTFS3=""; rm -rf "$R"; volume "$R"; adapt "$R"
has "fact mount journal not applied by hcimig: change 1b2c585 of its journal (0x23): a kind" "journal not understood: the record says why"
is "$(sed -n '/^fact mount journal not/,/^mount ntfs3$/p' "$T/log" | tr '\n' ',')" "fact mount journal not applied by hcimig: $(cat "$T/journal"),losetup -f,dmsetup create 0 2048 snapshot /dev/none /dev/loop7 N 8,dmsetup info minor,mount ntfs3 on the layer,umount,dmsetup remove,losetup -d,fact mount journal_ntfs3 the kernel's driver gets through it, tried on a layer over the volume,mount ntfs3," "journal not understood: the kernel's driver has to get through it on a layer over the volume first"
is "$(cat "$T/mounted")" ntfs3 "journal not understood, the kernel's driver takes it: it applies it"
has "WARN: Windows volume /dev/none: hcimig does not know everything in the journal of its unfinished changes, so the kernel's driver applied it. Look at the volume once on the new VM: chkdsk C: /scan" "journal not understood, the kernel's driver takes it: said, with what to do"
is "$(grep -c WARN "$T/log")" 1 "and nothing else"
: > "$T/log"; STARTS=""; FOUND_OS=1; starts_is yes; starts_result; has "RESULT starts=yes" "journal not understood, the kernel's driver takes it: the new VM starts"
ls /tmp | grep -v "^winwrite" | grep . && fail "something is left in /tmp" || ok "nothing of the try is left"

# untouched WHAT: neither can apply it, and nobody writes to the volume. ntfs-3g would: it
# empties such a journal and goes on.
OPEN="Windows had not closed its system volume when this copy was made: it was running, or had lost its power. Its unfinished changes cannot be applied here, so nothing was changed in the copy. Shut Windows down on the source (shutdown /s /t 0) and copy it once more while it is off."
untouched() {
  [ ! -e "$T/mounted" ] && ok "$1: no driver opens the volume for writing" || fail "$1: mounted by $(cat "$T/mounted")"
  is "$(grep -o '^ntfs-sds\|^ntfsfix\|^ntfs-journal --mark\|^mount ntfs-3g' "$T/log" | tr '\n' ',')" "" "$1: and nothing else writes to it"
  is "$(diff -r "$R" "$T/open-was" && echo same)" same "$1: the volume is as it was copied"
  has "WARN: Windows volume /dev/none: $OPEN" "$1: said, with what to do"; is "$(grep -c WARN "$T/log")" 1 "$1: once"
  has "mark mount fail Windows volume /dev/none: its journal cannot be applied here, nothing was written to it" "$1: the step has not ended well"
  : > "$T/log"; STARTS=""; FOUND_OS=1; starts_is yes; starts_result
  has "RESULT starts=no|$OPEN" "$1: and the cutover waits for a person, before anything is done to the source"
}
rm -rf "$R" "$T/open-was"; volume "$R"; cp -a "$R" "$T/open-was"
TRY=no; adapt "$R"
has "fact mount journal_ntfs3 not applied by the kernel's driver: $(SAID /dev/dm-7); ntfs3(dm-7): Mark volume as dirty due to NTFS errors ntfs3(dm-7): volume is dirty and \"force\" flag is not set!" "journal not applied by either: the record has the kernel's own reason"
is "$(grep '^losetup\|^dmsetup' "$T/log" | tail -n 2 | tr '\n' ',')" "dmsetup remove,losetup -d," "journal not applied by either: the layer is taken away again"
untouched "journal not applied by either"
LAYER=no; adapt "$R"; has "fact mount journal_ntfs3 not applied by the kernel's driver: no layer over the volume could be made to try it on" "no layer: the record says so"; untouched "no layer"
LAYER=""; TRY=""; NTFS3=no; adapt "$R"; has "fact mount ntfs3 not used: $(SAID /dev/none); ntfs3(none): volume is dirty and \"force\" flag is not set!" "taken on the layer, refused on the volume: the record has the kernel's own reason"; untouched "taken on the layer, refused on the volume"
TRY=no; ADAPT_IS=0; adapt "$R"; ADAPT_IS=1
has "so nothing was changed in it. hcimig's agent is still in the copy: uninstall it on the new machine" "left as it is, journal not applied: what is left in the copy is said"
is "$(ls "$T/mounted" 2>/dev/null)" "" "left as it is, journal not applied: nobody writes to it"
: > "$T/log"; STARTS=""; FOUND_OS=1; starts_is yes; starts_result; has "RESULT starts=yes" "left as it is: its own Windows applies the journal, nothing waits"
TRY=""; WIN_OPEN=""

# The kernel's driver does not take a volume that Windows had closed.
rm "$T/journal-fail" "$T/mark-fail"; echo "$M" > "$T/mark"; echo "nothing to do: Windows has closed the volume" > "$T/journal"
R=$T/refused; volume "$R"; adapt "$R"
is "$(cat "$T/mounted")" ntfs-3g "refused, journal empty: the other driver is used"; lacks WARN "refused, journal empty: nothing is lost, nothing is said"
has "fact mount ntfs3 not used: $(SAID /dev/none); ntfs3(none): volume is dirty and \"force\" flag is not set!" "refused: the record has the kernel's own reason"
lacks "ntfsfix" "refused, journal empty: no check is asked for"
NTFS3=""

# --------------------------------------------- 5. a volume with little room
# full ROOT KB: so much is left free.
full() { rm -f "$1/fill"; dd if=/dev/zero of="$1/fill" bs=1k count=$(( $(room_on "$1") - $2 )) 2>/dev/null; }
whole() { # every file placed is one of the tools image's, to the byte
  local f n=0
  while IFS= read -r f; do
    cmp -s "$f" "$TOOLS/$(basename "$(dirname "$f")")/Win10/amd64/$(basename "$f")" || { fail "$1: $f is not whole"; n=1; }
  done < <(find "$P/Windows/Drivers" -type f)
  [ "$n" = 0 ] && ok "$1: what was placed is whole"
}
head -c 9000000 /dev/urandom > "$TOOLS/ModuleWin.bin"; head -c 300000 /dev/urandom > "$TOOLS/viostor/Win10/amd64/viostor.sys"
R=/full; volume "$R"; full "$R" 38000; adapt "$R"
is "$WIN_VIRTIO/$WIN_NETKVM" injected/staged "38 MB free: the drivers are placed"
whole "38 MB free"
is "$TOOLS_SCHEDULED" "" "38 MB free: the tools' installer is not copied"
has "WARN: guest tools: not installed by hcimig: the installer needs" "38 MB free: and that is said, with what to do"
[ -e "$R/Windows/Temp/hcimig-vmtools" ] && fail "38 MB free: a part of the installer is there" || ok "38 MB free: nothing of the installer is left"
[ -s "$R/Windows/Temp/hcimig-firstboot/hcimig-run.cmd" ] && ok "38 MB free: the first-start script is there" || fail "38 MB free: no first-start script"
is "$(val "$C/SYSTEM" '\ControlSet001\Services\viostor' Start)" 0 "38 MB free: the registry is changed"
rm -rf "$R"/*; volume "$R"; full "$R" 4000; adapt "$R"
is "$WIN_VIRTIO/$WIN_NETKVM/$TOOLS_SCHEDULED/${FIRSTBOOT_PLACED#0}" "///" "4 MB free: nothing is placed"
has "MB are free on the volume" "4 MB free: and that is said"
[ -e "$C/SYSTEM.hcimig-bak" ] && fail "4 MB free: a copy of SYSTEM was made" || ok "4 MB free: no copy of SYSTEM"
is "$(ls "$R/Windows/System32/drivers" "$R/Windows/Drivers" 2>/dev/null | grep -c viostor)" 0 "4 MB free: nor a driver that is not registered"
is "$(val "$C/SYSTEM" '\ControlSet001\Services\storahci' Start)/$(val "$C/SYSTEM" '\App' Port)" 0/8443 "4 MB free: the registry is changed all the same, and whole"
rm -rf "$R"/*; volume "$R"; full "$R" 0; cp "$R/Windows/System32/config/SYSTEM" "$T/was"; adapt "$R"
hivexsh "$C/SYSTEM" <<<'ls' >/dev/null 2>&1 && "$HCIMIG_BIN" hive check "$C/SYSTEM" && ok "nothing free: the registry is whole" || fail "nothing free: the registry is damaged"
is "$(find "$R" -name '*hcimig*')" "" "nothing free: no part of a file is left"

# --------------------------------------------- 6. how often a registry file is read
# Each of the tools reads the whole file for one question, and so does each step of a change.
# One process that keeps the files open answers in their place: with the same words, for every
# kind of value there is.
cat > "$T/kinds.pl" <<'PL'
use strict; use warnings; use Win::Hivex; use Encode;
my $h = Win::Hivex->open($ARGV[0], write => 1) or die; my $k = $h->node_add_child($h->root, "Kinds"); $h->node_add_child($h->root, "Empty");
my $u = sub { encode("UTF-16LE", $_[0]) }; my ($thai, $cafe) = ("\xe0\xb9\x84\xe0\xb8\x97\xe0\xb8\xa2", "Caf\xc3\xa9"); # names: UTF-8
$h->node_set_value($k, { key => $_->[0], t => $_->[1], value => $_->[2] }) for (["none", 0, ""], ["none4", 0, "\0\1\2\3"], ["sz", 1, $u->("plain\0")], ["szopen", 1, $u->("no end")], ["szempty", 1, ""], ["sz0", 1, "\0\0"], ["said", 1, $u->("\x{0e44}\x{0e17}\x{0e22} \"quoted\" back\\slash \\0101\0")],
  ["junk", 1, $u->("short\0") . "\xff\xd8\x00\xdc\xff"], ["bad", 1, "\x00\xd8A\0\0\0"], ["exp", 2, $u->("%SystemRoot%\\x\0")], ["link", 6, $u->("\\Registry\\Machine\0")], ["bin", 3, join("", map { chr } 0 .. 255)], ["binempty", 3, ""], ["big", 3, "ab\n" x 9000], ["dw", 4, pack("V", 7)], ["dwneg", 4, pack("V", 0xffffffff)],
  ["dwbe", 5, pack("N", 258)], ["dwshort", 4, "ab"], ["qw", 11, pack("Q<", 1 << 40)], ["qwneg", 11, "\xff" x 8], ["qwshort", 11, "abcd"], ["multi", 7, $u->("one\0two\0\0")], ["multione", 7, $u->("one\0\0")], ["multinone", 7, "\0\0"], ["multiempty", 7, ""], ["multiopen", 7, $u->("one\0two")], ["multigap", 7, $u->("one\0\0two\0\0")],
  ["res", 8, "abc"], ["odd", 0xffff0012, "abc"], ["", 1, $u->("the default\0")], ["with space ", 1, $u->("x\0")], ["a\"b\\c", 4, pack("V", 1)], ["*IfType", 4, pack("V", 6)], [$cafe, 1, $u->("latin\0")], [$thai, 1, $u->("thai\0")]);
for my $n ("b", "A", "_x", "a1", "B 2", "Z", "{GUID}", $cafe, $thai, ".dot", "with space ", "0001", "#hash", "%SystemRoot%") { my $c = $h->node_add_child($k, $n); $h->node_set_value($c, { key => "n", t => 1, value => $u->("x\0") }); $h->node_add_child($c, "sub") }
$h->commit(undef);
PL
Q=$T/kinds; python3 "$T/mkhive.py" "$Q"; perl "$T/kinds.pl" "$Q" || fail "no registry file with every kind of value"
mkdir "$T/bin" "$T/bin2"; for t in hivexget hivexsh hivexregedit; do printf '#!/bin/bash\necho "$(basename "$0") $*" >> %s\nexec %s "$@"\n' "$T/asked" "$(type -P $t)" > "$T/bin/$t"; done; chmod +x "$T/bin"/*; WAS=$PATH; PATH=$T/bin:$PATH
N=0; : > "$T/other"
both() { # the call: once with the process, once without
  local x y; : > "$T/asked"; "$@" > "$T/a" 2>/dev/null; x=$?; [ ! -s "$T/asked" ] || echo "asked the tool: $*" >> "$T/other"
  ( HIVE_PID=""; "$@" ) > "$T/b" 2>/dev/null; y=$?; N=$((N+1)); [ -s "$T/asked" ] || echo "the tool was not asked at all: $*" >> "$T/other"
  [ $((x != 0)) = $((y != 0)) ] && cmp -s "$T/a" "$T/b" || { echo "$x or $y: $*: $(head -c 200 "$T/a" | od -c | head -2) or $(head -c 200 "$T/b" | od -c | head -2)" >> "$T/other"; }
}
told() { printf "$1" | hivexsh "$Q"; }
hive_session; [ -n "$HIVE_PID" ] && ok "a process that keeps the files open is there" || fail "there is no process that keeps the files open"
for v in none none4 sz szopen szempty sz0 said junk bad exp link bin binempty big dw dwneg dwbe dwshort qw qwneg qwshort multi multione multinone multiempty multiopen multigap res odd "" @ "with space " "with space" 'a"b\c' '*IfType' "$(printf 'Caf\303\251')" "$(printf 'Caf\351')" "$(printf '\340\271\204\340\270\227\340\270\242')" SZ nothere; do
  both hivexget "$Q" '\Kinds' "$v"; both hivexget "$Q" '\kinds' "$v"
done
for c in 'cd \\Kinds\nlsval\n' 'cd \\Kinds\nls\n' 'cd \\\nls\n' 'ls\n' 'cd \\Empty\nls\nlsval\n' 'cd \\Kinds\\A\nls\nlsval n\ncd ..\nls\n' 'cd \\Kinds\\nothere\nls\n' 'ls\ncd \\nothere\nls\n' '  cd   \\Kinds  \n\n# comment\n LS \n' 'cd Kinds\\\\A\\.\\..\\b\nlsval\n' 'cd \\..\\..\\Kinds\nls\n' '' 'cd \\Kinds\\with space \nls' 'cd \\Kinds\\#hash\nlsval n\n' 'cd \\Kinds\\%%SystemRoot%%\nlsval n\n'; do both told "$c"; done
for k in '\Kinds' '\' '\Empty' '\nothere' '\Kinds\A' 'Kinds\B 2'; do for o in "" --unsafe-printable-strings; do both hivexregedit --export $o "$Q" "$k"; both hivexregedit --export $o --prefix 'HKEY_LOCAL_MACHINE\X' "$Q" "$k"; done; done
both hivexget "$Q" '\Nothere' x; both hivexget "$Q" '\Kinds'; both hivexget "$T/no file" '\x' y; echo text > "$T/text"; both hivexget "$T/text" '\x' y
is "$(cat "$T/other")" "" "$N questions: the same answers as from the tools, which are not asked"
: > "$T/other"; for c in 'cd \\\\Kinds\nls\n' 'cd\n' 'nonsense\n' 'ls x\n' 'cd \\Kinds\nquit\nls\n'; do both told "$c"; done
is "$(grep -c '^asked the tool' "$T/other")/$(wc -l < "$T/other")" 5/5 "what it does not know, the tool is asked"
: > "$T/asked"; n=$(for i in $(seq 60); do hivexget "$Q" '\Kinds' dw; done | while read -r a; do echo "$a$(hivexget "$Q" '\Kinds' sz)$(hivexget "$Q" '\Kinds' big | wc -c)"; done | sort | uniq -c | tr -s ' ')
is "$n/$(wc -l < "$T/asked")" " 60 7plain27000/0" "two that ask at the same time each get their own answer"
hive_get v "$Q" '\Kinds' multi all; hive_get w "$Q" '\Kinds' multi; hive_get x "$Q" '\Kinds' szempty; hive_get y "$Q" '\Kinds' said upper; hive_get z "$Q" '\Kinds' nothere; hive_get g "$Q" '\Kinds' none4 digits
is "$v|$w|$x|$y|$z|$g" "$(printf 'one\ntwo')|one||$(hivexget "$Q" '\Kinds' said | tr a-z A-Z)||" "a value into a variable"
( HIVE_PID=""; hive_get w "$Q" '\Kinds' said; echo "$w" ) | cmp -s - <(hivexget "$Q" '\Kinds' said) && ok "and the same without the process" || fail "a value into a variable, without the process"
change "$Q" SYSTEM "[$S\\\\Kinds]\r\n\"sz\"=\"other\"\r\n\r\n"; is "$(hivexget "$Q" '\Kinds' sz)" other "a file that was changed meanwhile is read again"
kill -9 "$HIVE_PID"; : > "$T/asked"; is "$(hivexget "$Q" '\Kinds' sz)$(hivexget "$Q" '\Kinds' dw)" other7 "the process dies: the tools answer"
wait "$HIVE_PID" 2>/dev/null; hive_get v "$Q" '\Kinds' dw; is "$v$(told 'cd \\Empty\nls\n')$(hivexregedit --export "$Q" '\Empty' | tail -n 2 | tr -d '\n')" "7[\\Empty]" "and every later question too"
hive_session_end; is "$HIVE_PID" "" "and its end is no trouble"
PATH=$WAS

# A Windows Server 2022 as it comes from VMware: one card with a fixed address and one of earlier
# hardware among eleven adapters of Windows' own, VMware Tools, hcimig's agent with its task.
cat > "$T/vmware.pl" <<'PL'
use strict; use warnings; use Win::Hivex; use Encode;
my ($f, $kind) = @ARGV; my $h = Win::Hivex->open($f, write => 1) or die;
sub u { encode("UTF-16LE", $_[0] . "\0") }
sub put { my ($p, %v) = @_; my $n = $h->root; $n = $h->node_get_child($n, $_) || $h->node_add_child($n, $_) for split /\\/, $p; # name => number, "text" or [type, content]
  for my $k (sort keys %v) { my $v = $v{$k}; $h->node_set_value($n, ref $v ? { key => $k, t => $v->[0], value => $v->[0] == 7 ? join("", map { u($_) } @{$v->[1]}) . "\0\0" : $v->[0] == 3 ? $v->[1] : u($v->[1]) }
    : $v =~ /^\d+$/ ? { key => $k, t => 4, value => pack("V", $v) } : { key => $k, t => 1, value => u($v) }) } }
if ($kind eq "SYSTEM") {
  my $c = "ControlSet001"; my $net = "{4d36e972-e325-11ce-bfc1-08002be10318}";
  put("$c\\Services\\$_", Start => 3, Type => 1) for qw(atapi intelide pciide vmusbmouse intelppm); put("$c\\Services\\storahci\\StartOverride", 0 => 3);
  put("$c\\Services\\$_", Start => 2, Type => 16, ImagePath => [2, "\"C:\\Program Files\\VMware\\VMware Tools\\$_.exe\""]) for qw(VMTools VGAuthService vm3dservice);
  put("$c\\Services\\$_", Start => 0, Type => 1) for qw(vmci vsock pvscsi vm3dmp vmhgfs vmmouse vmxnet3ndis6); put("$c\\Services\\partmgr\\Parameters", SanPolicy => 1); put("$c\\Control\\CrashControl", AutoReboot => 1);
  for my $i (0 .. 12) {
    my $g = sprintf("{%08X-1111-2222-3333-44444444%04X}", 0xa1b2c300 + $i, $i); my $card = $i == 1 || $i == 11;
    my $pnp = $card ? ($i == 1 ? "PCI\\VEN_15AD&DEV_07B0&SUBSYS_07B015AD&REV_01\\005056FFFFAA000100" : "PCI\\VEN_8086&DEV_10D3&SUBSYS_07D015AD&REV_00\\000C29FFFFBB000B00") : "SWD\\MSRRAS\\MS_$i";
    put(sprintf("$c\\Control\\Class\\$net\\%04d", $i), NetCfgInstanceId => $g, Characteristics => $card ? 132 : 41, DeviceInstanceID => $pnp, NetLuidIndex => 32768 + $i, "*IfType" => 6);
    put("$c\\Control\\Network\\\U$net\E\\$g\\Connection", Name => $i == 1 ? "Ethernet0" : $i == 11 ? "Ethernet1" : "Local Area Connection* $i", PnpInstanceID => $pnp);
    put("$c\\Services\\Tcpip\\Parameters\\Interfaces\\$g", EnableDHCP => $i == 1 ? 0 : 1, NameServer => $i == 1 ? "192.0.2.53,192.0.2.54" : "", Domain => "", $i == 1 ? (IPAddress => [7, ["192.0.2.10"]], SubnetMask => [7, ["255.255.255.0"]], DefaultGateway => [7, ["192.0.2.1"]], TcpAckFrequency => 1) : ());
    put("$c\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$g", NetbiosOptions => $i == 1 ? 2 : 0, NameServerList => [7, $i == 1 ? ["192.0.2.61", "192.0.2.62"] : []]); put("$c\\Services\\Tcpip6\\Parameters\\Interfaces\\$g", $i == 1 ? (NameServer => "2001:db8::53") : (Dhcpv6State => 0));
    put("$c\\Enum\\$pnp", ConfigFlags => 0, LocationInformation => "PCI bus 3, device 0, function 0") if $card;
  }
  put("$c\\Services\\SharedAccess\\Parameters\\FirewallPolicy\\FirewallRules", map { ("rule$_" => "v2.30|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=$_|Name=rule $_|" . ($_ == 7 ? "IF={A1B2C301-1111-2222-3333-444444440001}|" : "")) } 1 .. 40);
  put("$c\\Enum\\ACPI\\GenuineIntel_-_Intel64_Family_6_Model_85\\$_", Service => "intelppm", ClassGUID => "{50127dc3-0f36-415e-a6cc-4cb3be910b65}") for 0 .. 1;
} else {
  put("Microsoft\\Windows\\CurrentVersion", DevicePath => [2, "%SystemRoot%\\inf"]); put("Microsoft\\PowerShell\\3\\PowerShellEngine", PowerShellVersion => "5.1.20348.1"); my $guid = "{9F9DC2B4-1F36-4E5B-9A14-0E5B3E1C2D11}";
  put("Microsoft\\Windows\\CurrentVersion\\Uninstall\\$guid", DisplayName => "VMware Tools", DisplayVersion => "12.3.5.22544099", UninstallString => "MsiExec.exe /I$guid", WindowsInstaller => 1);
  my $t = "Microsoft\\Windows NT\\CurrentVersion\\Schedule\\TaskCache";
  for my $n ("hcimig-agent", "Other") { my $id = $n eq "Other" ? "{00000002-1111-2222-3333-444444444444}" : "{00000001-1111-2222-3333-444444444444}"; put("$t\\Tree\\$n", Id => $id); put("$t\\Tasks\\$id", Path => "\\$n", Hash => [3, "x" x 32]); put("$t\\Boot\\$id") }
}
$h->commit(undef);
PL
for b in nics linuxaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
V=$T/vm; volume "$V"; for h in SYSTEM SOFTWARE; do f=$V/Windows/System32/config/$h; "$HCIMIG_BIN" hive settle "$f" "$T/s" > /dev/null; cat "$T/s" > "$f"; : > "$f.LOG1"; perl "$T/vmware.pl" "$f" $h || fail "the registry of the VM from VMware could not be made"; done
mkdir -p "$V/Windows/System32/Tasks"; echo '<Task/>' > "$V/Windows/System32/Tasks/hcimig-agent"
echo '{"machine":{"platform":"vmware","nics":[{"name":"Network adapter 1","mac":"00:50:56:aa:00:01"}]},"options":{}}' > "$T/job.json"; JOB=$T/job.json HCIMIG_LOCAL_MACS="fe:fc:fe:00:00:01" NDISK=1
OPT=([agent_cleanup]=1 [agent_os]=windows [agent_system_drive]=C: [remove_old_tools]=1 [agent_paths]="$(printf 'task\thcimig-agent')"); cp -a "$V" "$T/vm0"
# Who reads a whole file: every program with hivex, and "hcimig hive".
printf '#!/bin/bash\nc=$(cat); f=${1:-$(sed -n "s/^load //p" <<<"$c")}\necho "hivexsh ${f##*/}" >> %s\ngrep -v "^load " <<<"$c" | exec %s "$f"\n' "$T/read" "$(type -P hivexsh)" > "$T/bin2/hivexsh"
printf 'package HiveRead; use Win::Hivex; my $o = \\&Win::Hivex::open; no warnings; *Win::Hivex::open = sub { my $f = $_[1]; $f =~ s{.*/}{}; open(my $l, ">>", "%s"); print $l ($0 eq "-e" ? "kept" : "hivexregedit", " $f\\n"); close $l; goto &$o }; 1;\n' "$T/read" > "$T/HiveRead.pm"
printf '#!/bin/bash\nif [ "$1" = hive ]; then echo "$2 ${3##*/}" >> %s; [ "$2" != put ] || grep -l "/${4##*/}$" /proc/[0-9]*/maps 2>/dev/null >> %s; fi\nexec %s "$@"\n' "$T/read" "$T/mapped" "$HCIMIG_BIN" > "$T/bin2/hcimig"
chmod +x "$T/bin2"/*; REAL=$HCIMIG_BIN HCIMIG_BIN=$T/bin2/hcimig PATH=$T/bin2:$PATH; export PERL5OPT="-I$T -MHiveRead"
: > "$T/read"; : > "$T/mapped"; AGENT_CLEANUP_DONE=0 AC_REMOVED=0; adapt "$V"; cp "$T/log" "$T/log1"; n=$(wc -l < "$T/read")
[ "$n" -le 14 ] && ok "a Windows with 13 adapters: its registry files are read from end to end $n times" || fail "a Windows with 13 adapters: its registry files are read $n times: $(sort "$T/read" | uniq -c | sort -rn)"
is "$(grep -c '^settle S' "$T/read")/$(grep -c '^put' "$T/read")/$(grep -c '^hivexsh' "$T/read")" 2/2/0 "each is looked through for its log once and written once, and no tool is asked"
is "$(cat "$T/mapped")" "" "nobody has a file open while it is written"; is "$HIVE_PID" "" "and at the end nothing is open on the volume"
has "RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns 192.0.2.53,192.0.2.54" "its network settings were read"
is "$(hivexsh "$C/SOFTWARE" <<<'cd \Microsoft\Windows NT\CurrentVersion\Schedule\TaskCache\Tree\hcimig-agent' >/dev/null 2>&1; echo $?)/$(grep -c 'agent cleanup: removed task hcimig-agent (its registration in the registry)' "$T/log")" 1/1 "the agent's task is gone, and that is said"
# The same without the process, with each change of SOFTWARE by itself.
eval "$(declare -f soft_later | sed '1s/soft_later/soft_one/')"; eval "$(declare -f hive_session | sed '1s/hive_session/session_one/')"
soft_later() { soft_one "$@"; soft_write "$C/SOFTWARE"; }; hive_session() { :; }
A=$T/vm1; mv "$V" "$A"; cp -a "$T/vm0" "$V"; C=$V/Windows/System32/config; : > "$T/read"; AGENT_CLEANUP_DONE=0 AC_REMOVED=0; adapt "$V"; n=$(wc -l < "$T/read")
[ "$n" -gt 300 ] && ok "without the process: $n times" || fail "without the process the files were read $n times only: this comparison says nothing"
for h in SYSTEM SOFTWARE; do hivexregedit --export "$A/Windows/System32/config/$h" '\' > "$T/one"; hivexregedit --export "$C/$h" '\' > "$T/two"; cmp "$T/one" "$T/two" && [ "$(wc -l < "$T/one")" -gt 30 ] && ok "$h is the same in both" || fail "$h is another one: $(diff "$T/one" "$T/two" | head -5)"; done
diff -r -x SYSTEM -x SOFTWARE -x SYSTEM.hcimig-bak "$A" "$V" > "$T/files" && ok "and so are all files" || fail "other files: $(head -5 "$T/files")"
same() { sed 's#/tmp/[A-Za-z0-9.]*##g' "$1" | sort; }; diff <(same "$T/log1") <(same "$T/log") > "$T/lines" && ok "and every line of the record" || fail "other lines: $(head -5 "$T/lines")"
unset -f soft_later hive_session; eval "$(declare -f soft_one | sed '1s/soft_one/soft_later/')"; eval "$(declare -f session_one | sed '1s/session_one/hive_session/')"
unset PERL5OPT; HCIMIG_BIN=$REAL PATH=$WAS

# What several parts write into SOFTWARE goes in together; one that cannot be written does not keep the others out.
R=$T/parts; volume "$R"; C=$R/Windows/System32/config; : > "$T/log"; said() { echo "$2 $1${HIVE_WHY:+ ($HIVE_WHY)}" >> "$T/log"; }
part() { printf 'Windows Registry Editor Version 5.00\r\n\r\n%b' "$2" > "$T/part$1"; soft_later "$T/part$1" said "part $1"; }
HIVE_WHY=""; part 1 "[$W\\\\Vendor]\r\n\"One\"=\"1\"\r\n\r\n"; part 2 "[$W\\\\Vendor]\r\n\"Two\"=\"2\"\r\n\r\n"; soft_write "$C/SOFTWARE"
is "$(val "$C/SOFTWARE" '\Vendor' One)$(val "$C/SOFTWARE" '\Vendor' Two)$(val "$C/SOFTWARE" '\Vendor' Licence)/$(grep '^part' "$T/log" | tr '\n' ',')" "12new/part 1 0,part 2 0," "two parts: both are written, and each is told"
part 3 "[$W\\\\Vendor]\r\n\"Three\"=\"3\"\r\n\r\n"; part 4 "[$W\\\\Vendor]\r\nnonsense\r\n\r\n"; part 5 "[$W\\\\Vendor]\r\n\"Five\"=\"5\"\r\n\r\n"; : > "$T/log"; soft_write "$C/SOFTWARE"
is "$(val "$C/SOFTWARE" '\Vendor' Three)$(val "$C/SOFTWARE" '\Vendor' Five)/$(grep '^part' "$T/log" | cut -c1-8 | tr '\n' ',')" "35/part 3 0,part 4 1,part 5 0," "one of three cannot be written: the others are, and it is told"
: > "$T/log"; soft_write "$C/SOFTWARE"; is "$(cat "$T/log")" "" "and nothing is left for later"

[ "$FAILS" = 0 ] && echo "all checks passed" || { echo "$FAILS check(s) FAILED"; exit 1; }
