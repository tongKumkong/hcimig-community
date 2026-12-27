#!/bin/sh
# Test what the new system does at its first start for the kernels that it does not
# start by itself (bootimg/rootfs/usr/lib/hcimig/finalize.sh, ramdisks_sh, and its
# call in run-once.sh), in a container:
#   scripts/test-finalize-otherkernels.sh
# The container's own root is the new system: the scripts run in it as they are, with
# stand-ins for the programs that make ramdisks and look into them. A made-up ramdisk
# is a text: the names of its files. What finalize.sh leaves for this work, and when,
# is in test-finalize-initramfs.sh.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  # /small: a /boot of 4 MiB.
  exec docker run --rm --tmpfs /small:size=4m -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-otherkernels.sh --inside
fi
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
D=/var/lib/hcimig-tools; LOG=/var/log/hcimig-vmtools.log; S=/t; FAILS=0; mkdir -p $S
ok() { echo "ok   $*"; }
fail() { echo "FAIL $*"; tail -n 12 "$LOG" 2>/dev/null | cut -c1-200 | sed 's/^/       /'; FAILS=$((FAILS+1)); }
want() { if [ "$2" = 0 ]; then ok "$1"; else fail "$1"; fi; } # DESCRIPTION STATUS
eval "$(sed -n "/^ramdisks_sh() {/,/^RAM$/p" "$FIN")
}"
ramdisks_sh > $S/ramdisks.sh; sed -n "/<<'RUN'$/,/^RUN$/p" "$FIN" | sed '1d;$d' > $S/run-once.sh
grep -q '^# end$' $S/ramdisks.sh && grep -q '^finish()' $S/run-once.sh; want "both scripts are found, and the first is whole" $?
prog() { cat > "/usr/local/bin/$1"; chmod 755 "/usr/local/bin/$1"; }
# The tool: every driver, what stands in tool-adds, and tool-size KiB more.
prog dracut <<'X'
#!/bin/bash
echo "${0##*/} $*, nice $(nice)" >> /t/calls
for o; do case "$o" in -*) ;; *) break ;; esac; shift; done
[ -e /t/tool-fails ] && { echo cut > "$1"; echo "E: it failed" >&2; exit 1; }
[ -e /t/tool-kills ] && { kill -9 -- "-$(cat /t/pid)"; exit 1; }   # the system goes down
{ [ -e /t/tool-forgets ] || for m in virtio_blk virtio_pci sd_mod; do echo "usr/lib/modules/$2/kernel/$m.ko.xz"; done
  cat /t/tool-adds; echo "made by ${0##*/}"; head -c "$(($(cat /t/tool-size) * 1024))" /dev/zero | tr '\0' x; } > "$1"
X
cp /usr/local/bin/dracut /usr/local/bin/mkinitramfs
prog lsinitrd <<'X'
#!/bin/sh
echo "Image: $1: 1M"; echo "Arguments: --add-drivers ' virtio_blk sd_mod '"; sed 's/^/-rw-r--r--   1 root     root         1234 Jan  1  1970 /' "$1"
X
prog lsinitramfs <<'X'
#!/bin/sh
cat "$1"
X
printf '#!/bin/sh\ncase "$*" in *FSTYPE*) echo xfs ;; *) echo /dev/mapper/rl-root ;; esac\n' | prog findmnt
printf '#!/bin/sh\ncat /t/below\n' | prog lsblk
have() { local k=$1 m; shift; for m in "$@"; do echo "usr/lib/modules/$k/kernel/$m.ko.xz"; done; } # KVER DRIVER...: names in a ramdisk
A=5.14.0-1.el9; B=5.14.0-2.el9; C=5.14.0-3.el9
fresh() { # TOOL: a system with three kernels that wait; A lacks a driver, B lacks none, C is a kernel that is gone
  rm -rf $D /boot/* /lib/modules $S/tool-* $S/calls $S/reports /var/lib/*.before-hcimig /etc/lvm /var/lib/initramfs-tools /etc/initramfs "$LOG"
  mkdir -p $D /lib/modules/$A/kernel /lib/modules/$B/kernel; cp $S/ramdisks.sh $S/run-once.sh $D/; : > $S/tool-adds; echo 1 > $S/tool-size; printf 'part\ndisk\n' > $S/below
  for k in $A $B; do for m in virtio_blk virtio_pci sd_mod; do : > /lib/modules/$k/kernel/$m.ko.xz; done; : > /lib/modules/$k/modules.builtin; done
  have $A sd_mod > /boot/initramfs-$A.img; have $B virtio_blk virtio_pci sd_mod > /boot/initramfs-$B.img; chmod 600 /boot/*
  printf 'tool %s\nneeds virtio_blk virtio_pci\n' "$1" > $D/ramdisks; for k in $A $C $B; do echo "later 0 $k /boot/initramfs-$k.img" >> $D/ramdisks; done
  printf '#!/bin/sh\nprintf "%%s|" "$@" >> /t/reports; echo >> /t/reports\n' > $D/report.sh
}
go() ( setsid -w sh -c 'echo $$ > /t/pid; exec sh /var/lib/hcimig-tools/ramdisks.sh' </dev/null >> "$LOG" 2>&1; ) 2>/dev/null
said() { sed 's/^\([0-9]* [0-9]*\) [0-9]* [0-9]* /\1 /' $D/ramdisks.done; } # what the manager will hear, without the times
old() { have $A sd_mod | cmp -s - /boot/initramfs-$A.img; } # A's is as it was
clean() { [ ! -e /var/tmp/hcimig-ramdisk.first ] && [ -z "$(ls /boot | grep hcimig)" ] && [ ! -e $D/ramdisks.old ] && [ ! -e $D/ramdisks.copy ]; }

fresh dracut; cp -p /boot/initramfs-$B.img $S/b; go
grep -q 'made by dracut' /boot/initramfs-$A.img && [ "$(stat -c %a /boot/initramfs-$A.img)" = 600 ] && [ "$(grep -c . $S/calls)" = 1 ]; want "a ramdisk without the driver is made anew with the system's tool, and keeps its rights" $?
cmp -s $S/b /boot/initramfs-$B.img && [ "$(stat -c %Y /boot/initramfs-$B.img)" = "$(stat -c %Y $S/b)" ]; want "one that has it is not touched, though another line of the tool names the driver" $?
[ "$(said)" = "2 0 tool=dracut;made=1;kept=1;left=" ]; want "the manager will hear how many: a kernel that is gone does not count ($(said))" $?
clean && [ ! -e $D/ramdisks ]; want "nothing of it stays" $?
fresh dracut; echo virtio_blk.ko > /lib/modules/$A/x; echo kernel/drivers/block/virtio_blk.ko > /lib/modules/$A/modules.builtin; rm /lib/modules/$A/kernel/virtio_pci.ko.xz; go
old && [ ! -e $S/calls ]; want "a driver that is built in, or that the kernel does not have, is not asked for" $?

fresh dracut; : > $S/tool-fails; go; r=$?
old && [ $r = 0 ] && clean && [ "$(said)" = "2 1 tool=dracut;made=0;kept=1;left=tool:$A," ] && grep -q 'it failed' $LOG; want "the tool fails: the old one is as it was, the kernel is named, and the tool's words are in the log ($(said))" $?
fresh dracut; : > $S/tool-forgets; go
old && clean && [ "$(said)" = "2 1 tool=dracut;made=0;kept=1;left=tool:$A," ]; want "a new one without the driver is not used" $?
fresh dracut; printf 'part\nlvm\ndisk\n' > $S/below; { have $A sd_mod; echo usr/sbin/lvm; echo etc/lvm; echo usr/sbin/mdadm; } > /boot/initramfs-$A.img; cp /boot/initramfs-$A.img $S/a; echo etc/lvm > $S/tool-adds; go
cmp -s $S/a /boot/initramfs-$A.img && [ "$(said)" = "2 1 tool=dracut;made=0;kept=1;left=tool:$A," ] && grep -q '(lvm)' $LOG; want "nor one that lost LVM, which the root is on" $?
fresh dracut; printf 'part\nlvm\ndisk\n' > $S/below; { have $A sd_mod; echo usr/sbin/lvm; echo usr/sbin/mdadm; } > /boot/initramfs-$A.img; echo usr/sbin/lvm > $S/tool-adds; go
grep -q 'made by dracut' /boot/initramfs-$A.img; want "  one without mdadm is, where no part of the root is on a RAID set any more" $?

# What was changed for the new disks stands in every ramdisk.
fresh dracut; sed -i '2a anew 1' $D/ramdisks; go
[ "$(said)" = "2 0 tool=dracut;made=2;kept=0;left=" ]; want "after a change of LVM's settings or RAID sets all are made anew" $?
fresh dracut; mkdir /etc/lvm; sleep 1.1; : > /etc/lvm/lvm.conf; go
[ "$(said)" = "2 0 tool=dracut;made=2;kept=0;left=" ]; want "so are those older than LVM's settings" $?

# A /boot without room for both.
small() { rm -rf /small/*; { cat /boot/initramfs-$A.img; head -c 1500000 /dev/zero | tr '\0' x; } > /small/initramfs-$A.img; cp /small/initramfs-$A.img $S/a; head -c "$1" /dev/zero > /small/other; sed -i "s#/boot/initramfs-$A.img#/small/initramfs-$A.img#" $D/ramdisks; } # BYTES USED BY OTHERS
fresh dracut; small 1000000; echo 1700 > $S/tool-size; go
grep -q 'made by dracut' /small/initramfs-$A.img && [ "$(stat -c %s /small/initramfs-$A.img)" -gt 1700000 ] && clean && [ "$(said)" = "2 0 tool=dracut;made=1;kept=1;left=" ]; want "no room for both: the new one takes the room of the old one" $?
fresh dracut; small 1000000; echo 3000 > $S/tool-size; go
cmp -s $S/a /small/initramfs-$A.img && [ ! -e /small/initramfs-$A.img.hcimig-new ] && clean && [ "$(said)" = "2 1 tool=dracut;made=0;kept=1;left=room:$A," ] && grep -q 'MiB are free in /small' $LOG; want "no room for it at all: said as that, and the old one is as it was" $?
fresh dracut; small 1000000; mv /small/initramfs-$A.img $D/ramdisks.old; echo half > /small/initramfs-$A.img; sed -i "s/^later 0 $A/later 1 $A/" $D/ramdisks; : > $S/tool-fails; go
cmp -s $S/a /small/initramfs-$A.img && clean; want "the system went down while it was written there: the old one is put back first" $?

# The system goes down in the middle.
fresh dracut; : > $S/tool-kills; go; r=$?
[ $r != 0 ] && old && [ ! -e $D/ramdisks.done ] && grep -qx "later 1 $A /boot/initramfs-$A.img" $D/ramdisks; want "ended in the middle: the old one is as it was, and nothing is said yet" $?
rm $S/tool-kills; go; [ "$(said)" = "2 0 tool=dracut;made=1;kept=1;left=" ] && clean; want "  the next start goes on with it, and then says all" $?
fresh dracut; : > $S/tool-kills; go; go; go
old && [ "$(grep -c . $S/calls)" = 2 ] && [ "$(said)" = "2 1 tool=dracut;made=0;kept=1;left=tool:$A," ] && clean; want "  one that ends the system each time is tried twice, and the others have their turn" $?
fresh dracut; mkdir $D/ramdisks.new; go
old && [ ! -e $S/calls ] && [ ! -e $D/ramdisks.done ] && [ "$(grep -c ^later $D/ramdisks)" = 3 ] && [ ! -e /var/tmp/hcimig-ramdisk.first ]; want "where the list cannot be written, nothing is begun" $?

fresh update-initramfs; mkdir -p /var/lib/initramfs-tools /etc/initramfs/post-update.d; echo old > /var/lib/initramfs-tools/$A; printf '#!/bin/sh\necho "$@" > /t/told\n' > /etc/initramfs/post-update.d/boot; chmod 755 /etc/initramfs/post-update.d/boot; go
grep -q 'made by mkinitramfs' /boot/initramfs-$A.img && [ "$(sha1sum /boot/initramfs-$A.img)" = "$(cat /var/lib/initramfs-tools/$A)" ] && [ "$(cat $S/told)" = "$A /boot/initramfs-$A.img" ]; want "Debian, Ubuntu: the tool's note and those that want to be told follow" $?

# In the first start itself.
installer() { printf '#!/bin/sh\nls %s > /t/at-install; cat %s/attempts > /t/tries 2>/dev/null; echo "install $*" >> /t/calls; exit %s\n' $D $D "$1" > $D/install.sh; } # STATUS
once() ( setsid -w sh -c 'echo $$ > /t/pid; exec sh /var/lib/hcimig-tools/run-once.sh' </dev/null >/dev/null 2>&1; ) 2>/dev/null
fresh dracut; installer 0; once
[ "$(sed 's/ .*nice/ nice/' $S/calls | tr '\n' ' ')" = "dracut nice 10 install -scmtinstall " ] && ! grep -q '^ramdisks$' $S/at-install && [ ! -e $D ]; want "the ramdisks come before the platform's installer, which wants them, and behind everything else that runs" $?
[ "$(cut -d'|' -f 1-3,6 $S/reports | sort | tr '\n' ' ')" = "ok|1|0|done ramdisks|2|0|tool=dracut;made=1;kept=1;left= start|1|| " ]; want "  the manager hears of them once, beside what it hears of the installer ($(cut -d'|' -f 1-3,6 $S/reports | sort | tr '\n' ' '))" $?
fresh dracut; installer 0; sed -i '2i [ "$1" != ramdisks ] || { sleep 2; ls /t/at-install; } >> /t/slow 2>\&1' $D/report.sh; rm -f $S/at-install $S/slow; once
[ "$(cat $S/slow)" = /t/at-install ] && grep -q '^ramdisks|' $S/reports && [ ! -e $D ]; want "  the installer does not wait for a manager that is slow, and nothing goes before it has heard" $?
fresh dracut; installer 3; rm -f $S/tries; : > $S/tool-kills; once
[ ! -e $S/tries ] && [ ! -e $D/attempts ] && [ "$(cut -d'|' -f 1,2 $S/reports)" = "start|1" ]; want "a system that goes down while they are made has used none of the installer's tries" $?
rm $S/tool-kills; once; [ "$(cat $D/attempts)" = 1 ] && [ ! -e $D/ramdisks ] && grep -q '^failed|1|3|' $S/reports; want "  the next start makes them, and then its first" $?
once; once; [ -e $D/install.sh ] && [ -z "$(ls $D | grep ramdisks)" ] && grep -q '^gave-up|3|3|' $S/reports; want "  after the third the installer stays for a run by hand, and nothing of the ramdisks" $?
fresh dracut; once
[ "$(cut -d'|' -f 1,2 $S/reports | tr '\n' ' ')" = "up|1 ramdisks|2 " ] && grep -q 'made by dracut' /boot/initramfs-$A.img && [ ! -e $D ]; want "without the platform's tools: the system says that it is up, then makes them, and all goes" $?
fresh dracut; echo 0 > $D/ended; mv $D/ramdisks $D/ramdisks.done; echo "2 0 9 1 tool=dracut;made=2;kept=0;left=" > $D/ramdisks.done; once
[ "$(cat $S/reports)" = "ramdisks|2|0|9|1|tool=dracut;made=2;kept=0;left=|" ] && [ ! -e $D ]; want "a restart before the manager had heard: it is said then" $?
fresh dracut; mkdir $D/ramdisks.new; once
[ -e $D/ramdisks ] && [ -e $D/run-once.sh ] && old; rmdir $D/ramdisks.new; : > $S/reports; once; [ "$(cut -d'|' -f 1,2 $S/reports | tr '\n' ' ')" = "up|1 ramdisks|2 " ] && [ ! -e $D ]; want "a list that cannot be written: the work stays for the next start" $?
[ "$FAILS" = 0 ] && echo "ALL OK" || { echo "$FAILS check(s) failed"; exit 1; }
