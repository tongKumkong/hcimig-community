#!/bin/sh
# Test the SELinux part of bootimg/rootfs/usr/lib/hcimig/finalize.sh (between
# "# BEGIN selinux" and "# END selinux") in a container:
#   scripts/test-finalize-selinux.sh
# A folder on a tmpfs stands in for the guest; a small script for its
# matchpathcon. Needs the right to set security.* attributes (--privileged).
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged --tmpfs /g -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-selinux.sh --inside
fi
command -v getfattr >/dev/null || { apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq attr >/dev/null 2>&1; }
command -v getfattr >/dev/null || { echo "FAIL attr is not available in the test container"; exit 1; }
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh; T=$(mktemp -d); FAILS=0; WARNINGS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; WARNINGS=$((WARNINGS+1)); }
fact() { :; }
eval "$(sed -n '/^# BEGIN selinux/,/^# END selinux/p' "$FIN")"
type selinux_labels >/dev/null 2>&1 || { fail "function not found"; exit 1; }
# The guest's program, as guest_run starts it: paths as the guest sees them.
POLICY=1; ASKED=$T/asked
guest_run() {
  shift; [ "$1" = matchpathcon ] || return 127; shift
  local p l; echo start >> "$ASKED.starts"
  for p in "$@"; do
    echo "$p" >> "$ASKED"; [ "$POLICY" = 1 ] || return 127
    case "$p" in /etc/ld.so.cache) l=system_u:object_r:ld_so_cache_t:s0 ;; /var/lib/rpm*) l=system_u:object_r:rpm_var_lib_t:s0 ;; /tmp/*) echo '<<none>>'; continue ;; *) l='bad; label $(x)' ;; esac
    printf '%s\t%s\n' "$p" "$l"
  done
}
lab() { setfattr -h -n security.selinux -v "$1" "$2"; }
guest() { # MODE
  R=/g/$1; umount "$R/boot/efi" 2>/dev/null; rm -rf "$R" "$ASKED" "$ASKED.starts"; : > "$ASKED"; mkdir -p "$R/etc/selinux" "$R/var/lib/rpm" "$R/var/www" "$R/tmp" "$R/usr/lib" "$T/out"
  mkdir -p "$R/usr/share/a/b/c" "$R/usr/share/quiet" "$R/var/lib/docker/x" "$R/boot/efi"; echo old > "$R/usr/share/quiet/old"
  [ -z "${EARLY:-}" ] || { (cd "$R/usr/lib" && seq -f 'so%g' 3000 | xargs touch); echo x > "$R/etc/early"; }
  ln -s usr/lib "$R/lib"; echo "# SELINUX= one of" > "$R/etc/selinux/config"; echo "SELINUX=$1" >> "$R/etc/selinux/config"
  echo old > "$R/etc/passwd"; echo old > "$R/etc/bare"
  if [ "$1" != disabled ]; then
    find "$R" -exec setfattr -h -n security.selinux -v system_u:object_r:etc_t:s0 {} +
    lab system_u:object_r:tmp_t:s0 "$R/tmp"; setfattr -x security.selinux "$R/etc/bare"
    [ ! -e "$R/etc/early" ] || setfattr -x security.selinux "$R/etc/early"
  fi
  mount -t ramfs none "$R/boot/efi"   # a file system without labels, as an EFI partition
  sleep 0.1; selinux_mark; sleep 0.1
  rm -f "$R/etc/ld.so.cache"; echo new > "$R/etc/ld.so.cache"; echo new > "$R/var/lib/rpm/Packages"; echo new > "$R/usr/lib/dated"; touch -d 2001-01-01 "$R/usr/lib/dated"; echo new > "$R/tmp/x"; echo new > "$R/etc/other file"
  echo new >> "$R/etc/passwd"; echo new > "$R/var/www/data"; ln -s "$T/out/victim" "$R/etc/link"; echo v > "$T/out/victim"
  echo new > "$R/var/lib/docker/x/data"; echo new > "$R/boot/efi/grub.cfg"
  [ -z "${DEEP:-}" ] || { mkdir "$R/usr/share/a/b/c/new"; echo new > "$R/usr/share/a/b/c/new/file"; echo new >> "$R/usr/share/quiet/old"; }
}
guest enforcing; selinux_labels "$R"
is "$(sel_label "$R/etc/ld.so.cache")" system_u:object_r:ld_so_cache_t:s0 "the library cache has the label of the guest's policy"
is "$(sel_label "$R/var/lib/rpm/Packages")" system_u:object_r:rpm_var_lib_t:s0 "the package database too"
is "$(sel_label "$R/usr/lib/dated")" system_u:object_r:etc_t:s0 "a file written now with an old date (a package manager's way) is found"
is "$(sel_label "$R/tmp/x")" system_u:object_r:tmp_t:s0 "a path the policy names no label for takes its folder's"
is "$(sel_label "$R/etc/other file")" system_u:object_r:etc_t:s0 "an answer that is no label is not used; a name with a space works"
is "$(sel_label "$R/etc/passwd")" system_u:object_r:etc_t:s0 "a file that has its label keeps it"
is "$(sel_label "$R/etc/bare")" "" "a file that had none on the source is not touched"
is "$(sel_label "$R/var/www/data")" "" "the machine's own data is not walked"
is "$(sel_label "$R/var/lib/docker/x/data")" "" "nor what its containers wrote"
is "$(sel_label "$R/etc/link")" system_u:object_r:etc_t:s0 "a link gets the label itself"
is "$(sel_label "$T/out/victim")" "" "what it leads to is left alone"
grep -q passwd "$ASKED" && fail "asked about a labelled file" || ok "only files without a label are asked about"
grep -q "6 file(s) written here got their label (named by the system's own policy)" "$T/log" && ok "the record says how many" || fail "the record: $(cat "$T/log")"
is "$(cat "$ASKED.starts")" start "the policy is read once for all of them"
is "$WARNINGS" 0 "no warning"
[ -z "$SEL_MARK" ] && ok "the time mark is removed" || fail "mark left"
: > "$T/log"; DEEP=1; guest enforcing; selinux_labels "$R"; DEEP=""
is "$(sel_label "$R/usr/share/a/b/c/new") $(sel_label "$R/usr/share/a/b/c/new/file")" "system_u:object_r:etc_t:s0 system_u:object_r:etc_t:s0" "a new folder far below, and what is in it"
is "$(sort "$ASKED" | uniq -d)" "" "nothing is asked about twice"
grep -q "8 file(s) written here got their label" "$T/log" && ok "each is counted once" || fail "the record: $(cat "$T/log")"
is "$WARNINGS" 0 "a file on the EFI partition, which has no labels, is no warning"
: > "$T/log"; POLICY=0; guest permissive; selinux_labels "$R"
is "$(sel_label "$R/etc/ld.so.cache")" system_u:object_r:etc_t:s0 "a guest without matchpathcon: the folder's label"
grep -q "from their folder" "$T/log" && ok "and the record says so" || fail "the record: $(cat "$T/log")"
: > "$T/log"; guest disabled; selinux_labels "$R"
is "$(sel_label "$R/etc/ld.so.cache")" "" "SELinux switched off in the guest: nothing is labelled"
[ ! -s "$T/log" ] && [ ! -s "$ASKED" ] && ok "and nothing is said or asked" || fail "said: $(cat "$T/log")"
rm -rf /g/none; mkdir -p /g/none/etc; R=/g/none; selinux_mark; echo x > "$R/etc/y"; selinux_labels "$R"
is "$(sel_label "$R/etc/y")" "" "a guest without SELinux at all: nothing"
# The source's clock was ahead: what it wrote is newer than all that is done here. (Its 3000
# files are there before the mark, and are touched again after what is written here: so their
# folders have the time of what was written here, as they would have.)
ahead() { # a guest with 3000 such files and one without a label, all newer than the mark the step makes for "now"
  unset -f mktemp; POLICY=1; EARLY=1; guest enforcing; EARLY=""; sleep 0.1; HERE=$(date +%s.%N); sleep 0.1
  find "$R/usr/lib" -name 'so*' -exec touch {} +; touch "$R/etc/early"
  mktemp() { local f; f=$(command mktemp "$@") && { [ -d "$f" ] || touch -d "@$HERE" "$f"; } && echo "$f"; }
}
getfattr() { echo x >> "$T/programs"; command getfattr "$@"; }
: > "$T/log"; ahead; : > "$T/programs"; selinux_labels "$R"
is "$(sel_label "$R/etc/ld.so.cache")" system_u:object_r:ld_so_cache_t:s0 "a source whose clock was ahead: what was written here is found"
is "$(sel_label "$R/etc/early")" "" "a file of its own without a label is not touched"
grep -q "6 file(s) written here" "$T/log" && ok "the record counts what was written here only" || fail "the record: $(cat "$T/log")"
[ "$(wc -l < "$T/programs")" -lt 40 ] && ok "no program is started for each of its files" || fail "$(wc -l < "$T/programs") programs for the labels"
ahead; SEL_CLOCK=$((SEL_CLOCK + 60)); selinux_labels "$R"
is "$(sel_label "$R/etc/early")" system_u:object_r:etc_t:s0 "this VM's clock was set meanwhile: nothing newer is left out"
unset -f mktemp getfattr
# In the script itself: marked before the guest's programs, labelled after.
m=$(grep -n '^  selinux_mark$' "$FIN" | cut -d: -f1); o=$(grep -n '^  linux_old_tools "\$R"' "$FIN" | cut -d: -f1); i=$(grep -n '^  linux_ramdisks ide$' "$FIN" | cut -d: -f1); e=$(grep -n '^  selinux_labels "\$R"' "$FIN" | cut -d: -f1)
[ -n "$m" ] && [ "$m" -lt "$o" ] && [ "$i" -lt "$e" ] && ok "marked before the old tools' removal, labelled after the ramdisk" || fail "order ($m $o $i $e)"
[ "$FAILS" = 0 ] && echo "ALL OK" || { echo "$FAILS FAILED"; exit 1; }
