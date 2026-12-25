#!/bin/sh
# What the kernel's driver ntfs3 leaves in an NTFS volume's list of descriptors
# when the adaptation adds one, and that nothing of it stays: with the kernel and
# the programs of the boot image (Ubuntu 26.04), started in QEMU without any help
# of the hardware:   scripts/test-ntfs3-descriptors.sh
# ntfs-3g writes the descriptors that Windows would have written. Then rubbish
# goes where Windows leaves what the disk held before: behind the last entry.
# The adaptation's own functions (win_lock_tree, umount_windows) and `hcimig
# ntfs-sds` do the rest (scripts/ntfs3/guest.sh). What comes out is looked at by
# a reader that shares nothing with hcimig (scripts/ntfs3/sdslist.py), and by
# ntfs-3g's ntfssecaudit.
# Kernel and programs are fetched once, into the Docker volume hcimig-kern.
# Nothing else of the host is used or written.
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/hcimig-ntfs3.XXXXXX"); trap 'rm -rf "$work"' EXIT
docker run --rm --platform linux/amd64 -v hcimig-kern:/out ubuntu:26.04 sh -c '
  [ ! -f /out/u26/root.gz ] || exit 0
  export DEBIAN_FRONTEND=noninteractive; set -e
  { apt-get update -qq; apt-get install -y -qq --no-install-recommends busybox-static zstd cpio attr ntfs-3g procps python3-minimal; } >/tmp/log 2>&1 || { cat /tmp/log; exit 1; }
  k=$(apt-cache depends linux-image-generic | sed -n "s/.*Depends: linux-image-\([0-9].*\)/\1/p" | head -n 1)
  mkdir /tmp/k; cd /tmp/k; apt-get download -qq "linux-image-$k" "linux-modules-$k"
  for d in *.deb; do dpkg-deb --fsys-tarfile "$d" | busybox tar -x; done
  mkdir -p /out/u26; f=$(find . -name "ntfs3.ko*" | head -n 1)
  case "$f" in *.zst) zstd -dqf "$f" -o /ntfs3.ko ;; *) cp "$f" /ntfs3.ko ;; esac
  cp "boot/vmlinuz-$k" /out/u26/vmlinuz
  cd /; find . -xdev \( -path ./proc -o -path ./sys -o -path ./dev -o -path ./out -o -path ./tmp -o -path ./var -o -path ./usr/share/doc -o -path ./usr/share/locale \) -prune -o -print |
    cpio -o -H newc 2>/dev/null | gzip -1 > /out/u26/root.new
  mv /out/u26/root.new /out/u26/root.gz'
docker run --rm -v "$root":/src:ro -v "$work":/work -v hcimig-gocache:/root/.cache -w /src -e CGO_ENABLED=0 -e GOARCH=amd64 \
  -e GOFLAGS=-buildvcs=false "${HCIMIG_GO_IMAGE:-golang:alpine}" go build -o /work/hcimig ./cmd/hcimig
docker run --rm -v "$root":/src:ro -v "$work":/work -v hcimig-kern:/out:ro alpine sh -c '
  set -e
  apk add -q --no-progress qemu-system-x86_64 cpio 2>&1 | grep -v "^  \*" || true
  mkdir -p /r/t /r/tmp /r/proc /r/sys /r/dev; cp /work/hcimig /src/bootimg/rootfs/usr/lib/hcimig/finalize.sh /src/scripts/ntfs3/sdslist.py /src/scripts/ntfs3/guest.sh /r/t/
  cat > /r/init <<EOF
#!/bin/busybox sh
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev; mount -t tmpfs tmp /tmp
busybox insmod /ntfs3.ko; bash /t/guest.sh; echo "GUEST-EXIT \$?"; sync; busybox poweroff -f
EOF
  chmod 755 /r/init /r/t/hcimig
  { cat /out/u26/root.gz; (cd /r && find . | cpio -o -H newc 2>/dev/null | gzip -1); } > /work/initrd
  for d in a b c; do truncate -s 64M /work/$d.img; set -- "$@" -drive "file=/work/$d.img,if=virtio,format=raw,cache=unsafe"; done
  timeout 1500 qemu-system-x86_64 -machine pc -cpu max -smp 2 -m 2048 -accel tcg,thread=multi -nographic -no-reboot -monitor none \
    -kernel /out/u26/vmlinuz -initrd /work/initrd -append "console=ttyS0 rdinit=/init panic=-1 quiet" "$@" < /dev/null > /work/serial 2>&1 || true
  tr -d "\r" < /work/serial > /work/log
  grep -aE "^(ok|FAIL|==|   |kernel:|GUEST-EXIT)|panic|Call Trace|ntfs3" /work/log || true
  grep -aq "^GUEST-EXIT 0" /work/log || { echo "FAIL the guest did not end well; its last lines:"; tail -n 30 /work/log; exit 1; }'
echo PASS
