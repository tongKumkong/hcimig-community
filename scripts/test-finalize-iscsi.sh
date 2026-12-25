#!/bin/sh
# Test what bootimg/rootfs/usr/lib/hcimig/finalize.sh does with the iSCSI
# storage a copied system signs in to by itself (fix_iscsi):
#   scripts/test-finalize-iscsi.sh
# Runs the block between "# BEGIN iscsi" and "# END iscsi" in a container
# against made-up entries. Nothing outside the container is written; the
# repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-iscsi.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/iscsi-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0; OUT=$T/out; R=$T/root; JOB=$T/job.json
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
log()  { echo "LOG $*" >> "$OUT"; }
fact() { echo "FACT $*" >> "$OUT"; }
warn() { echo "WARN $*" >> "$OUT"; }
eval "$(sed -n '/^edit_inplace() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
eval "$(sed -n '/^# BEGIN iscsi/,/^# END iscsi/p' "$FIN")"
type fix_iscsi >/dev/null 2>&1 && ok "the block loads on its own" || { fail "block not found"; exit 1; }

Q=iqn.2001-05.com.example
entry() { mkdir -p "$(dirname "$R/$1")"; printf '# BEGIN RECORD 2.1.9\nnode.name = %s\nnode.startup = %s\nnode.session.scan = auto\nnode.conn[0].address = 192.0.2.50\nnode.conn[0].startup = %s\n# END RECORD\n' "$Q" "$2" "$2" > "$R/$1"; }
startup() { sed -n 's/^node\.\(conn\[0\]\.\)\{0,1\}startup = //p' "$R/$1" | sort -u | tr '\n' ' ' | sed 's/ $//'; }
# vol1: one LUN over two paths, one path copied. vol2: one of two LUNs
# copied. vol3: left out. vol4: copied, signed in to by hand only.
entry "var/lib/iscsi/nodes/$Q:vol1/192.0.2.50,3260,1/default" automatic
entry "var/lib/iscsi/nodes/$Q:vol1/192.0.2.51,3260,1/default" onboot
entry "etc/iscsi/nodes/$Q:vol2/192.0.2.50,3260,1" automatic
entry "etc/iscsi/nodes/$Q:vol3/192.0.2.50,3260,1" automatic
entry "etc/iscsi/nodes/$Q:vol4/192.0.2.50,3260,1" manual
cat > "$JOB" <<JSON
{"machine":{"disks":[{"name":"sda"},{"name":"sdc"},{"name":"sdd"},{"name":"sdg"}],"iscsi":[
 {"target":"$Q:vol1","luns":[["sdb","sdc"]],"auto":true},
 {"target":"$Q:vol2","luns":[["sdd"],["sde"]],"auto":true},
 {"target":"$Q:vol3","luns":[["sdf"]],"auto":true},
 {"target":"$Q:vol4","luns":[["sdg"]]}]}}
JSON
fix_iscsi
[ "$(startup "var/lib/iscsi/nodes/$Q:vol1/192.0.2.50,3260,1/default")" = manual ] && ok "copied: the entry is set to manual" || fail "copied: $(cat "$R/var/lib/iscsi/nodes/$Q:vol1/192.0.2.50,3260,1/default")"
[ "$(startup "var/lib/iscsi/nodes/$Q:vol1/192.0.2.51,3260,1/default")" = manual ] && ok "copied: the entry of the second path too" || fail "copied: the second path still signs in"
[ "$(grep -c '' "$R/var/lib/iscsi/nodes/$Q:vol1/192.0.2.50,3260,1/default")" = 7 ] && ok "nothing else in the entry changed" || fail "the entry lost lines"
[ "$(startup "etc/iscsi/nodes/$Q:vol2/192.0.2.50,3260,1")" = automatic ] && ok "one of two LUNs copied: the entry stays" || fail "one of two LUNs copied: changed"
[ "$(startup "etc/iscsi/nodes/$Q:vol3/192.0.2.50,3260,1")" = automatic ] && ok "left out: the entry stays" || fail "left out: changed"
grep -q "LOG iSCSI: this system signs in to $Q:vol3 by itself, for disks that were not copied" "$OUT" && ok "left out: said in the record" || fail "left out: not said: $(cat "$OUT")"
grep -q "vol4" "$OUT" && fail "a target signed in to by hand is mentioned" || ok "signed in to by hand: nothing to do"
[ "$(grep -c '^FACT fstab change .*node.startup -> manual' "$OUT")" = 2 ] && ok "the changes are in the record" || fail "changes: $(grep FACT "$OUT")"
: > "$OUT"; fix_iscsi; grep -q "vol1" "$OUT" && fail "run again on the same disks: $(cat "$OUT")" || ok "run again on the same disks: nothing left to say of it"
# A file system without room: the entry stays, and the record says only that.
entry "var/lib/iscsi/nodes/$Q:vol1/192.0.2.50,3260,1/default" automatic
: > "$OUT"; ( free_bytes() { echo 0; }; fix_iscsi )
grep -q "^WARN .*vol1/192.0.2.50,3260,1/default could not be changed" "$OUT" && ! grep -q "vol1.*-> manual\|^WARN iSCSI" "$OUT" && ok "no room for the change: said, and not taken for made" || fail "no room: $(cat "$OUT")"
rm -rf "$R/var/lib/iscsi/nodes/$Q:vol1"
: > "$OUT"; fix_iscsi; grep -q "^WARN iSCSI: $Q:vol1" "$OUT" && ok "no entry to change is a warning" || fail "no warning: $(cat "$OUT")"
: > "$OUT"; echo '{"machine":{"disks":[{"name":"sda"}]}}' > "$JOB"; fix_iscsi; [ ! -s "$OUT" ] && ok "a machine without iSCSI: nothing said" || fail "said: $(cat "$OUT")"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
