#!/bin/bash
# The part of scripts/test-ntfs3-descriptors.sh that runs in the started kernel:
# /dev/vda, vdb and vdc are empty disks.
FAILS=0
ok() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILS=$((FAILS+1)); }
is() { if [ "$1" = "$2" ]; then ok "$3"; else fail "$3: \"$1\", expected \"$2\""; fi; }
like() { case "$1" in $2) ok "$3" ;; *) fail "$3: \"$1\"" ;; esac; }
eval "$(sed -n '/^win_sd_hex() {/,/^}/p; /^win_lock_tree() {/,/^}/p; /^umount_windows() {/,/^}/p; /^win_sds_gaps() {/,/^}/p; /^win_count_on() {/,/^}/p' /t/finalize.sh)"
log() { echo "   LOG $*"; }; warn() { echo "   WARN $*"; WARNED=$*; }; fact() { FACTS="$FACTS|$*"; echo "   FACT $*"; }
hive_session_end() { :; } # no registry file is open here
P=/tmp/p; WIN_JOURNAL=""; HCIMIG_BIN=/t/hcimig; PATH=/t:$PATH; mkdir -p "$P"
rubbish() { python3 /t/sdslist.py rubbish "$1" || fail "nothing was put behind the last entry of $1"; }
# whole DEV: every part of the list has its place on the disk, as Windows has it.
whole() { python3 /t/sdslist.py content "$1" > /tmp/sds && ntfscp -f -i -N '$SDS' "$1" /tmp/sds 9 || fail "the list of $1 was not written over"; blockdev --flushbufs "$1"; }
look() { local l; WRONG="not read"; l=$(python3 /t/sdslist.py show "$1") && eval "$l"; echo "   $1: $l"; }
sum() { blockdev --flushbufs "$1"; md5sum < "$1"; }
closed() { umount "$P"; while pgrep -f "ntfs-3g.*$1" >/dev/null; do sleep 0.2; done; blockdev --flushbufs "$1"; }
# windows DEV CLUSTER SECTORS N K: a volume with N descriptors of K entries, as ntfs-3g
# writes them. With SECTORS what was free on it lies in many pieces.
windows() {
  mkntfs -Q -F -c "$2" "$1" $3 >/dev/null 2>&1; ntfs-3g "$1" "$P" || return 1
  mkdir -p "$P/Windows/Temp"
  [ -z "$3" ] || { mkdir "$P/fill"; python3 /t/sdslist.py holes "$P/fill"; }
  python3 /t/sdslist.py give "$P/Windows" "$4" "$5" || fail "$1 was not filled"
  closed "$1"
}
adapted() { # DEV: what the adaptation sets
  mount -t ntfs3 -o rw,noatime "$1" "$P" || { dmesg | tail -n 5 | sed 's/^/   /'; return 1; }
  mkdir "$P/Windows/Temp/hcimig-firstboot"; echo x > "$P/Windows/Temp/hcimig-firstboot/hcimig-run.cmd"
  win_lock_tree "$P/Windows/Temp/hcimig-firstboot"
}
# What ntfs-3g's own check says: the entries of both copies, and its complaints. It does
# not know where the list ends and stumbles over what lies behind.
audit() { ntfssecaudit -a "$1" 2>&1 | awk '/ valid and / {printf "%s/%s ", $1, $4} /\*\*/ && !/too long .* stopping/ {print}'; }
echo "kernel: $(uname -r)"

echo "== a Windows volume with clusters of 4 KiB"
windows /dev/vda 4096 "" 30 3; look /dev/vda
is "$WRONG|$GAPS" "|" "the list of ntfs-3g is whole, as that of Windows"
rubbish /dev/vda; look /dev/vda; is "$WRONG|$GAPS" "|" "what lies behind the last entry is no fault"
a=$(sum /dev/vda); like "$(hcimig ntfs-sds /dev/vda)" "nothing to do: *" "a volume as Windows leaves it: nothing to do"
is "$(sum /dev/vda)" "$a" "and not a byte of it is written"
adapted /dev/vda && ok "the adaptation sets its descriptors through ntfs3" || fail "the descriptors were not set"
is "$(hcimig ntfs-sds /dev/vda 2>&1 | grep -c 'busy')" 1 "a volume that is mounted is refused"
umount "$P"; blockdev --flushbufs /dev/vda; n=$ENTRIES; look /dev/vda
is "$WRONG" "" "ntfs3's entries are whole"
[ "$ENTRIES" != "$n" ] && [ -n "$GAPS" ] && ok "but it leaves old disk content between two entries ($GAPS)" || fail "ntfs3 leaves no gap: this test proves nothing ($ENTRIES)"
out=$(hcimig ntfs-sds /dev/vda); echo "   $out"; like "$out" "zeroed * bytes in *" "hcimig writes the zeros"
blockdev --flushbufs /dev/vda; look /dev/vda; is "$WRONG|$GAPS" "|" "and the list is as Windows would have written it"
a=$(sum /dev/vda); like "$(hcimig ntfs-sds /dev/vda)" "nothing to do: *" "the second time there is nothing to do"; is "$(sum /dev/vda)" "$a" "and nothing is written"
is "$(audit /dev/vda)" "${ENTRIES%/*}/0 ${ENTRIES#*/}/0 " "ntfssecaudit finds every entry in both copies, and no error"
mount -t ntfs3 -o ro /dev/vda "$P"; f=$P/Windows/Temp/hcimig-firstboot
is "$(getfattr -h -e hex -n system.ntfs_security "$f/hcimig-run.cmd" 2>/dev/null | sed -n 's/.*=0x//p')" "$(win_sd_hex file | tr A-F a-f)" "the descriptor of the adaptation still reads as it was set"
is "$(find "$P/Windows" -maxdepth 1 -type f | wc -l)" 30 "all files are there"; umount "$P"

echo "== clusters of 512 bytes, several blocks in several pieces, unmounted by the adaptation itself"
windows /dev/vdb 512 65536 300 51; look /dev/vdb
FACTS=""; WARNED=""; ntfs-3g /dev/vdb "$P" && umount_windows /dev/vdb
[ "$HOLES" -gt 0 ] && [ -z "$FACTS$WARNED" ] && ok "what ntfs-3g leaves without a place on the disk is no fault" || fail "$HOLES holes in the list: $FACTS $WARNED"
whole /dev/vdb; rubbish /dev/vdb; look /dev/vdb
[ "$BLOCKS" -gt 1 ] && [ "$RUNS" -gt 9 ] && [ "$HOLES" = 0 ] && ok "$BLOCKS blocks in $RUNS pieces" || fail "$BLOCKS blocks, $RUNS pieces, $HOLES holes"
adapted /dev/vdb && ok "the adaptation sets its descriptors" || fail "the descriptors were not set"
FACTS=""; WARNED=""; umount_windows /dev/vdb; look /dev/vdb
is "$WRONG|$GAPS|$WARNED" "||" "after umount_windows the list is right"
like "$FACTS" "*unmount*zeroed *" "and the record says what was written"
is "$(audit /dev/vdb)" "${ENTRIES%/*}/0 ${ENTRIES#*/}/0 " "ntfssecaudit finds every entry in both copies, and no error"

echo "== the mark for the numbers of the journal, and a second adaptation of the same volume"
# number DEV N: file record 30 gets the number of a change, as Windows gives them.
number() {
  python3 - "$1" "$2" <<'PY'
import struct, sys
with open(sys.argv[1], "r+b") as d:
    b = d.read(512); cs = struct.unpack_from("<H", b, 11)[0] * b[13]; at = struct.unpack_from("<Q", b, 48)[0] * cs + 30 * 1024
    d.seek(at); assert d.read(4) == b"FILE"; d.seek(at + 8); d.write(struct.pack("<Q", int(sys.argv[2], 16)))
PY
  blockdev --flushbufs "$1"
}
windows /dev/vda 4096 "" 30 3; number /dev/vda 0x1027f88
for d in ntfs3 ntfs-3g ntfs3; do
  FACTS=""; WARNED=""; a=$(sum /dev/vda)
  like "$(hcimig ntfs-journal /dev/vda 2>&1)" "nothing to do: *" "nothing is waiting in its journal"; is "$(sum /dev/vda)" "$a" "and nothing is written"
  mount -t "$d" -o rw,noatime /dev/vda "$P" && ok "$d opens it for writing" || { dmesg | tail -n 5 | sed 's/^/   /'; fail "$d does not open it"; continue; }
  grep " $P " /proc/mounts | grep -q " rw," && echo "$d" > "$P/Windows/Temp/by-$d" && ok "and writes to it" || fail "$d does not write to it"
  umount_windows /dev/vda; is "$(ntfscat -f -i 2 /dev/vda 2>/dev/null | head -c 4)|$WARNED" "CHKD|" "its journal has the mark after that"
  # (ntfs-3g leaves a mark where it is, ntfs3 empties the journal again)
  [ "$d" = ntfs-3g ] || like "$FACTS" "*|unmount journal marked: Windows counts its changes on from 1067f88*" "and the record says it"
done
ntfs-3g -o ro /dev/vda "$P"; is "$(cat "$P/Windows/Temp/by-ntfs3" "$P/Windows/Temp/by-ntfs-3g" | tr '\n' ' ')" "ntfs3 ntfs-3g " "what was written is there"; closed /dev/vda

echo "== a list in so many pieces that two file records say where it lies"
windows /dev/vdb 512 32768 300 51; whole /dev/vdb; rubbish /dev/vdb; python3 /t/sdslist.py gap /dev/vdb 51; look /dev/vdb
[ "$PARTS" -gt 1 ] && [ -n "$GAPS" ] && ok "$RUNS pieces, said in $PARTS records, with a gap" || fail "$PARTS records, gaps: $GAPS"
like "$(hcimig ntfs-sds /dev/vdb)" "zeroed 24 bytes in 2 gap(s)*" "hcimig writes the zeros"; blockdev --flushbufs /dev/vdb; look /dev/vdb
is "$WRONG|$GAPS" "|" "and the list is right"
if adapted /dev/vdb; then echo "   ntfs3 adds to such a list"; else echo "   ntfs3 does not add to such a list: the adaptation says that the rights are not set offline"; fi
FACTS=""; WARNED=""; umount_windows /dev/vdb; look /dev/vdb; is "$WRONG|$GAPS|$WARNED" "||" "it is right after the adaptation too"
is "$(audit /dev/vdb)" "${ENTRIES%/*}/0 ${ENTRIES#*/}/0 " "ntfssecaudit finds every entry in both copies, and no error"

echo "== a block that is nearly full: the next descriptor does not fit in"
windows /dev/vdc 4096 "" 3 1700
for i in 1 2; do
  k=$(python3 /t/sdslist.py fit /dev/vdc); ntfs-3g /dev/vdc "$P"; python3 /t/sdslist.py give "$P/Windows/Temp" 1 "$k"; closed /dev/vdc
done
rubbish /dev/vdc; look /dev/vdc; n=$ENTRIES
[ "$END" -gt $((262144 - 100)) ] && [ "$WRONG|$GAPS" = "|" ] && ok "$((262144 - END)) bytes are left" || fail "the block is not full: $END"
if adapted /dev/vdc; then echo "   ntfs3 began a new block"; else echo "   ntfs3 did not begin a new block: the adaptation says that the rights are not set offline"; fi
umount_windows /dev/vdc; look /dev/vdc
is "$WRONG|$GAPS" "|" "the list is right"; [ "${ENTRIES%/*}" -ge "${n%/*}" ] && ok "and nothing is lost of it" || fail "$ENTRIES entries, before $n"
is "$(audit /dev/vdc)" "${ENTRIES%/*}/0 ${ENTRIES#*/}/0 " "ntfssecaudit finds every entry in both copies, and no error"
echo "$FAILS failed"; exit "$FAILS"
