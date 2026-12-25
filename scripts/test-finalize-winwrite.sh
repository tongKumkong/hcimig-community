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
for f in ci edit_inplace win_os_line win_sds_gaps umount_windows fix_windows; do eval "$(sed -n "/^$f() {/,/^}/p" "$FIN")"; done
for b in winwrite agent-cleanup winvirtio guesttools oldtools cardaddrs winnet guestaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
HCIMIG_BIN=/t/hcimig; WIN_JOURNAL=""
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
PROBE=0   # NTFS3=no: the kernel's driver refuses the volume; PROBE: what ntfs-3g.probe says of its journal
mount() { [ "$2" != ntfs3 ] || [ "${NTFS3:-}" != no ] || { echo "can't read superblock"; return 32; }; echo "$2" > "$T/mounted"; }
umount() { echo umount >> "$T/log"; }; blockdev() { :; }; pgrep() { return 1; }
# The volume is none here: "ntfs-sds" answers what $T/rights says (a real volume:
# test-ntfs3-descriptors.sh).
cat > "$T/hcimig" <<EOF
#!/bin/bash
[ "\$1" = ntfs-sds ] || exec $HCIMIG_BIN "\$@"
echo "\$*" >> $T/log; cat $T/rights; [ ! -e $T/rights-fail ]
EOF
chmod +x "$T/hcimig"; HCIMIG_BIN=$T/hcimig; echo "nothing to do: 2301 entries, 2301 in the second copy" > "$T/rights"
ntfs-3g.probe() { return "$PROBE"; }; ntfsfix() { echo "ntfsfix $*" >> "$T/log"; }
adapt() { # ROOT
  P=$1; : > "$T/log"; ADAPT=${ADAPT_IS:-1}; WINDOWS_DONE=0; VIRTIO_OK=0; AS_IS_LEFT=0; HCIMIG_TOOLS_DIR=$TOOLS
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
is "$(tail -n 3 "$T/log" | sed 's/ok .*/ok/' | tr '\n' ',')" "umount,ntfs-sds /dev/none,mark unmount ok," "adaptation: the list of access rights is looked at once the volume is unmounted; it was right, and nothing is said"

RUN=$(tr -d '\r' < "$P/Windows/Temp/hcimig-firstboot/hcimig-run.cmd")
is "$(val "$C/SYSTEM" '\ControlSet001\Control\CrashControl' AutoReboot)" 0 "a stop at the first start stays on the screen"
is "$(printf '%s\n' "$RUN" | sed -n '/^:remove$/{n;p;q}')" 'reg delete "HKLM\SYSTEM\CurrentControlSet\Control\CrashControl" /v AutoReboot /f >> "%LOG%" 2>&1' "the source had no such value: the end of the first start takes it away again"
for old in 1 0; do
  R=$T/crash$old; volume "$R"; rm -f "$R/Windows/System32/config/SYSTEM.LOG1"
  change "$R/Windows/System32/config/SYSTEM" SYSTEM "$(K "$S" ControlSet001 Control CrashControl)[$S\\\\ControlSet001\\\\Control\\\\CrashControl]\r\n\"AutoReboot\"=dword:0000000$old\r\n\r\n"
  adapt "$R"; is "$(val "$C/SYSTEM" '\ControlSet001\Control\CrashControl' AutoReboot)" 0 "the source had $old: off for the first start"
  is "$(grep -c "AutoReboot /t REG_DWORD /d $old /f" "$P/Windows/Temp/hcimig-firstboot/hcimig-run.cmd")" "$old" "the source had $old: $([ $old = 1 ] && echo "put back at its end" || echo "nothing to put back")"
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

# The kernel's driver does not take the volume.
NTFS3=no; R=$T/refused; volume "$R"; adapt "$R"
is "$(cat "$T/mounted")" ntfs-3g "refused, journal empty: the other driver is used"; lacks "journal in which NTFS" "refused, journal empty: nothing is lost, nothing is said"
lacks "ntfsfix" "refused, journal empty: no check is asked for"
PROBE=15; rm -rf "$R"; volume "$R"; adapt "$R"
has "WARN: Windows volume /dev/none: the copy was made while Windows was writing" "refused, journal in use: the loss is said, with what to do"
is "$(grep -c '^ntfsfix /dev/none' "$T/log")" 1 "refused, journal in use: Windows is told to check the volume"
[ "$(grep -n '^ntfsfix' "$T/log" | cut -d: -f1)" -gt "$(grep -n '^ntfs-sds' "$T/log" | cut -d: -f1)" ] && ok "refused, journal in use: after the last write" || fail "ntfsfix ran too early"
ADAPT_IS=0; adapt "$R"; is "$(grep -c '^ntfsfix' "$T/log")" 1 "refused, journal in use: also when the system is left as it is"
NTFS3=""; PROBE=0; ADAPT_IS=1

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

[ "$FAILS" = 0 ] && echo "all checks passed" || { echo "$FAILS check(s) FAILED"; exit 1; }
